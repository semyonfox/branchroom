// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	branchroom_model "gitea.dev/models/branchroom"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/util"
)

const publicationGitTimeout = 30 * time.Second

func publicPublicationRef(ctx context.Context, branch string) (string, error) {
	ref := git.BranchPrefix + branch
	if branch == "" || len(ref) > 277 || strings.HasPrefix(branch, "branchroom/") {
		return "", publicationInputError("invalid_target")
	}
	if err := gitcmd.NewCommand("check-ref-format").AddDynamicArguments(ref).WithTimeout(time.Second).RunWithStderr(ctx); err != nil {
		if gitcmd.IsErrorExitCode(err, 1) {
			return "", publicationInputError("invalid_target")
		}
		return "", fmt.Errorf("publicPublicationRef: %w", err.Unwrap())
	}
	return ref, nil
}

func publicationTargetHead(ctx context.Context, repository *repo_model.Repository, workspace *branchroom_model.Workspace, ref string) (string, error) {
	sha, err := reviewHead(ctx, repository.CodeStorageRepo(), workspace, ref)
	if err != nil && errors.Is(err, util.ErrInvalidArgument) {
		return "", publicationInputError("invalid_target")
	}
	return sha, err
}

func publicationAncestor(ctx context.Context, repo gitrepo.RepositoryFacade, ancestor, descendant string) (bool, error) {
	err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(ancestor, descendant).
		WithRepo(repo).WithTimeout(publicationGitTimeout).RunWithStderr(ctx)
	if err == nil || gitcmd.IsErrorExitCode(err, 1) {
		return err == nil, nil
	}
	return false, fmt.Errorf("publicationAncestor: %w", err.Unwrap())
}

func publicationObject(ctx context.Context, repo gitrepo.RepositoryFacade, expression string) (oid, kind string, err error) {
	output, _, runErr := gitcmd.NewCommand("cat-file", "--batch-check=%(objectname) %(objecttype)").
		WithStdinBytes(expression + "\n").WithRepo(repo).WithTimeout(time.Second).RunStdString(ctx)
	if runErr != nil {
		return "", "", fmt.Errorf("publicationObject: %w", runErr.Unwrap())
	}
	oid, kind, _ = strings.Cut(strings.TrimSpace(output), " ")
	return oid, kind, nil
}

func publicationPatch(ctx context.Context, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) ([]byte, string, error) {
	if !branchroom_model.IsGitObjectID(publication.SourceSHA) || !branchroom_model.IsGitObjectID(publication.TargetSHA) {
		return nil, "", util.NewNotExistErrorf("Branchroom publication inputs do not exist")
	}
	_, targetKind, err := publicationObject(ctx, restricted, publication.TargetSHA)
	if err != nil {
		return nil, "", err
	}
	if targetKind != "commit" {
		return nil, "", publicationInputError("merge_target")
	}
	ancestor, err := publicationAncestor(ctx, restricted, publication.TargetSHA, publication.SourceSHA)
	if err != nil {
		return nil, "", err
	}
	if !ancestor {
		return nil, "", publicationInputError("merge_target")
	}
	tree, kind, err := publicationObject(ctx, restricted, publication.SourceSHA+"^{tree}")
	if err != nil {
		return nil, "", err
	}
	if kind != "tree" || !branchroom_model.IsGitObjectID(tree) {
		return nil, "", util.NewNotExistErrorf("Branchroom publication tree does not exist")
	}
	scan := gitcmd.NewCommand("grep", "-a", "-q", "--all-match",
		"-e", "^version https://git-lfs[.]github[.]com/spec/v1", "-e", "^oid sha256:", "-e", "^size [0-9]").
		AddDynamicArguments(publication.SourceSHA).AddArguments("--").WithRepo(restricted).WithTimeout(publicationGitTimeout)
	if err := scan.RunWithStderr(ctx); err == nil {
		return nil, "", publicationInputError("lfs")
	} else if !gitcmd.IsErrorExitCode(err, 1) {
		return nil, "", fmt.Errorf("publicationPatch: %w", err.Unwrap())
	}

	command := gitcmd.NewCommand("diff", "--binary", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color",
		"--src-prefix=a/", "--dst-prefix=b/", "--no-relative", "--ignore-submodules=none", "--submodule=short").
		AddDynamicArguments(publication.TargetSHA, publication.SourceSHA).AddArguments("--").WithRepo(restricted).WithTimeout(publicationGitTimeout)
	reader, closeReader := command.MakeStdoutPipe()
	defer closeReader()
	var patch []byte
	patchErr := command.WithPipelineFunc(func(ctx gitcmd.Context) error {
		var err error
		patch, err = io.ReadAll(io.LimitReader(reader, maxReviewDiffBytes+1))
		if err == nil && len(patch) > maxReviewDiffBytes {
			return ctx.CancelPipeline(nil)
		}
		return err
	}).RunWithStderr(ctx)
	if patchErr != nil {
		return nil, "", fmt.Errorf("publicationPatch: %w", patchErr.Unwrap())
	}
	if len(patch) > maxReviewDiffBytes {
		return nil, "", publicationInputError("too_large")
	}
	if len(patch) == 0 {
		return nil, "", publicationInputError("empty")
	}
	return patch, tree, nil
}

func buildPublicationCandidate(ctx context.Context, repository *repo_model.Repository, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication, patch []byte, expectedTree string) (string, string, func(), error) {
	path, err := os.MkdirTemp("", "branchroom-publication-")
	if err != nil {
		return "", "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(path) }
	keep := false
	defer func() {
		if !keep {
			cleanup()
		}
	}()
	temp := gitrepo.RepositoryUnmanaged(path)
	init := gitcmd.NewCommand("init", "--bare", "--template=").
		AddOptionValues("--object-format", repository.ObjectFormatName).WithDir(path)
	fetch := gitcmd.NewCommand("fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules").
		AddDashesAndList(gitrepo.RepoLocalPath(repository.CodeStorageRepo()), publication.TargetSHA).WithRepo(temp)
	index := gitcmd.NewCommand("read-tree").AddDynamicArguments(publication.TargetSHA).WithRepo(temp)
	apply := gitcmd.NewCommand("apply", "--cached", "--whitespace=nowarn", "-").WithStdinBytes(patch).WithRepo(temp)
	for _, command := range []*gitcmd.Command{init, fetch, index, apply} {
		if err := command.WithTimeout(publicationGitTimeout).RunWithStderr(ctx); err != nil {
			return "", "", nil, fmt.Errorf("buildPublicationCandidate: %w", err.Unwrap())
		}
	}
	tree, _, gitErr := gitcmd.NewCommand("write-tree").WithRepo(temp).WithTimeout(publicationGitTimeout).RunStdString(ctx)
	if gitErr != nil {
		return "", "", nil, fmt.Errorf("buildPublicationCandidate: %w", gitErr.Unwrap())
	}
	if strings.TrimSpace(tree) != expectedTree {
		return "", "", nil, errors.New("buildPublicationCandidate: applied patch did not reproduce the source tree")
	}
	date := "@" + strconv.FormatInt(int64(publication.CreatedUnix), 10) + " +0000"
	candidate, _, gitErr := gitcmd.NewCommand("commit-tree", "--no-gpg-sign").AddDynamicArguments(expectedTree).
		AddOptionValues("-p", publication.TargetSHA).
		WithStdinBytes("Apply reviewed changes\n").WithRepo(temp).WithTimeout(publicationGitTimeout).
		WithEnv(append(os.Environ(),
			"GIT_AUTHOR_NAME=Branchroom", "GIT_AUTHOR_EMAIL=branchroom@localhost", "GIT_AUTHOR_DATE="+date,
			"GIT_COMMITTER_NAME=Branchroom", "GIT_COMMITTER_EMAIL=branchroom@localhost", "GIT_COMMITTER_DATE="+date,
		)).RunStdString(ctx)
	if gitErr != nil {
		return "", "", nil, fmt.Errorf("buildPublicationCandidate: %w", gitErr.Unwrap())
	}
	candidate = strings.TrimSpace(candidate)
	if !branchroom_model.IsGitObjectID(candidate) {
		return "", "", nil, errors.New("buildPublicationCandidate: Git did not return a commit ID")
	}
	_, kind, err := publicationObject(ctx, restricted, candidate)
	if err != nil {
		return "", "", nil, err
	}
	if kind == "commit" {
		return "", "", nil, publicationInputError("candidate_exists")
	}
	keep = true
	return path, candidate, cleanup, nil
}
