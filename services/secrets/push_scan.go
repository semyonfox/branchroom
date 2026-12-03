// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package secrets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	pull_model "gitea.dev/models/pull"
	system_model "gitea.dev/models/system"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/private"
	"gitea.dev/modules/secretscan"
	"gitea.dev/modules/setting"
)

const (
	maxUTF16BlobBytes = 1024 * 1024 // larger binaries are not opened to look for a UTF-16 BOM
	maxFindings       = 5
)

// PushScanLimits bounds the work performed by one scan. Integration tests use smaller limits.
var PushScanLimits = struct {
	Bytes   int64
	Timeout time.Duration
}{Bytes: 32 * 1024 * 1024, Timeout: 30 * time.Second}

var (
	errPushScanBytes   = errors.New("the secret scan exceeded its size limit")
	errPushScanTimeout = errors.New("the secret scan ran out of time")
)

// IsIncompletePushScan reports whether the scan stopped at an enforceable scan limit.
func IsIncompletePushScan(err error) bool {
	return errors.Is(err, errPushScanBytes) || errors.Is(err, errPushScanTimeout)
}

// ScanPush checks the files added or changed in commits entering the repository.
func ScanPush(ctx context.Context, repo git.RepositoryFacade, env []string, newCommitIDs ...string) ([]secretscan.Finding, error) {
	if !setting.SecretScanning.PushProtection || len(newCommitIDs) == 0 {
		return nil, nil
	}
	scanCtx, cancel := context.WithTimeoutCause(ctx, PushScanLimits.Timeout, errPushScanTimeout)
	defer cancel()
	findings, err := scanPush(scanCtx, repo, env, newCommitIDs)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(context.Cause(scanCtx), errPushScanTimeout):
		return findings, errPushScanTimeout
	case errors.Is(err, errPushScanBytes):
		return findings, errPushScanBytes
	default:
		return findings, err
	}
}

func scanPush(ctx context.Context, repo git.RepositoryFacade, env, newCommitIDs []string) ([]secretscan.Finding, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	batch, err := git.NewBatchWithEnv(ctx, repo, env)
	if err != nil {
		return nil, err
	}
	defer batch.Close()

	tips := make(map[string]struct{}, len(newCommitIDs))
	var commits []string
	for _, oid := range newCommitIDs {
		info, err := batch.QueryInfo(oid + "^{}")
		if err != nil {
			return nil, err
		}
		if _, seen := tips[info.ID]; info.Type == string(git.ObjectCommit) && !seen {
			commits = append(commits, info.ID)
			tips[info.ID] = struct{}{}
		}
	}
	if len(commits) == 0 {
		return nil, nil
	}

	// an empty worktree and index prevent Git from loading attributes from the commits
	worktree, cleanup, err := setting.AppDataTempDir("secret-scan").MkdirTempRandom("worktree-")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if env == nil {
		env = os.Environ()
	}
	scanEnv := append(slices.Clone(env), "GIT_WORK_TREE="+worktree, "GIT_INDEX_FILE="+filepath.Join(worktree, "index"), "GIT_ATTR_NOSYSTEM=1")

	budget := &patchBudget{remaining: PushScanLimits.Bytes}
	readBlob := func(oid string) ([]byte, error) {
		info, err := batch.QueryInfo(oid)
		if err != nil || info.Type != string(git.ObjectBlob) || info.Size < 2 || info.Size > maxUTF16BlobBytes {
			return nil, err
		}
		_, reader, err := batch.QueryContent(oid)
		if err != nil {
			return nil, err
		}
		bom, err := reader.Peek(2)
		if err != nil {
			return nil, err
		}
		if !(bom[0] == 0xff && bom[1] == 0xfe || bom[0] == 0xfe && bom[1] == 0xff) {
			_, err = reader.Discard(int(info.Size) + 1)
			return nil, err
		}
		if info.Size > budget.remaining {
			return nil, errPushScanBytes
		}
		budget.remaining -= info.Size
		data := make([]byte, info.Size)
		if _, err := io.ReadFull(reader, data); err != nil {
			return nil, err
		}
		_, err = reader.Discard(1)
		return data, err
	}

	queuePrefix := strings.TrimPrefix(pull_model.MergeQueueRefPrefix(), git.BranchPrefix)
	cmd := gitcmd.NewCommand("log", "--patch", "--diff-merges=combined", "--full-index", "--no-abbrev", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", "--no-ext-diff", "--no-textconv", "--format=commit:%H").
		AddConfig("core.attributesFile", os.DevNull).
		AddDynamicArguments(commits...).AddArguments("--not").
		AddOptionFormat("--exclude=%s*", queuePrefix).AddArguments("--branches", "--tags", "--")
	stdout, closeStdout := cmd.MakeStdoutPipe()
	defer closeStdout()
	budget.source = stdout

	var findings []secretscan.Finding
	runErr := cmd.WithEnv(scanEnv).WithRepo(repo).
		WithPipelineFunc(func(gitCtx gitcmd.Context) error {
			var err error
			findings, err = setting.SecretScanningScanner.PatchWithBlobs(budget, maxFindings, readBlob)
			if err != nil || len(findings) >= maxFindings {
				return gitCtx.CancelPipeline(err)
			}
			return nil
		}).
		RunWithStderr(ctx)
	return findings, runErr
}

type patchBudget struct {
	source    io.Reader
	remaining int64
}

func (b *patchBudget) Read(buf []byte) (int, error) {
	if b.remaining > 0 || len(buf) == 0 {
		n, err := b.source.Read(buf[:min(int64(len(buf)), b.remaining)])
		b.remaining -= int64(n)
		return n, err
	}
	var overflow [1]byte
	n, err := b.source.Read(overflow[:])
	if n > 0 {
		return 0, errPushScanBytes
	}
	return 0, err
}

// PushProtectionMessage describes the scan outcome without returning complete credentials.
func PushProtectionMessage(target string, findings []secretscan.Finding, incomplete error, allowBypass bool) string {
	var msg strings.Builder
	if incomplete != nil {
		fmt.Fprintf(&msg, "Update to %s rejected because %s. Retry or split the update into smaller pushes.\n", target, incomplete)
	} else {
		fmt.Fprintf(&msg, "Update to %s rejected because it adds what look like secrets.\n", target)
	}
	for _, f := range findings {
		fmt.Fprintf(&msg, "  %s in %s, commit %s: %s\n", f.Kind, f.Path, f.Commit[:min(len(f.Commit), 10)], f.Redacted)
	}
	if len(findings) > 0 {
		msg.WriteString("Remove any real secrets from the commits and revoke them.\n")
	}
	if allowBypass {
		msg.WriteString("After reviewing the commits, you can retry the push with -o " + private.GitPushOptionAllowSecrets + "=true. The bypass requires a site admin notice.")
	}
	return strings.TrimSpace(msg.String())
}

// RecordPushBypass leaves a site-admin notice containing only redacted matches.
func RecordPushBypass(ctx context.Context, username, repoName, target string, findings []secretscan.Finding, incomplete error) error {
	var desc strings.Builder
	fmt.Fprintf(&desc, "%s bypassed secret push protection on %s, %s:", username, repoName, target)
	if incomplete != nil {
		fmt.Fprintf(&desc, " %s;", incomplete)
	}
	for _, f := range findings {
		fmt.Fprintf(&desc, " %s in %s (%s), commit %.10s;", f.Kind, f.Path, f.Redacted, f.Commit)
	}
	return system_model.CreateNotice(ctx, system_model.NoticeRepository, strings.TrimSuffix(desc.String(), ";"))
}
