// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	branchroom_model "gitea.dev/models/branchroom"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/setting"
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
	// an empty worktree and index also override the bare repository's HEAD fallback on Git 2.34
	worktree, cleanup, err := setting.AppDataTempDir("git-repo-content").MkdirTempRandom("publication-diff-")
	if err != nil {
		return nil, "", err
	}
	defer cleanup()
	env := append(os.Environ(), "GIT_WORK_TREE="+worktree, "GIT_INDEX_FILE="+filepath.Join(worktree, "index"), "GIT_ATTR_NOSYSTEM=1")
	diff := func(command *gitcmd.Command) *gitcmd.Command {
		return command.AddArguments("--no-renames", "--no-ext-diff", "--no-textconv", "--no-color",
			"--src-prefix=a/", "--dst-prefix=b/", "--no-relative", "--ignore-submodules=none", "--submodule=short").
			AddConfig("core.attributesFile", os.DevNull).
			AddDynamicArguments(publication.TargetSHA, publication.SourceSHA).AddArguments("--").
			WithEnv(env).WithRepo(restricted).WithTimeout(publicationGitTimeout)
	}
	changes, err := publicationDiffOutput(ctx, diff(gitcmd.NewCommand("diff", "--raw", "--numstat", "-z", "--no-abbrev")))
	if err != nil {
		return nil, "", err
	}
	if err := validatePublicationChanges(ctx, restricted, changes); err != nil {
		return nil, "", err
	}
	patch, err := publicationDiffOutput(ctx, diff(gitcmd.NewCommand("diff", "--patch", "--full-index")))
	if err != nil {
		return nil, "", err
	}
	if len(patch) == 0 {
		return nil, "", publicationInputError("empty")
	}
	return patch, tree, nil
}

func publicationDiffOutput(ctx context.Context, command *gitcmd.Command) ([]byte, error) {
	reader, closeReader := command.MakeStdoutPipe()
	defer closeReader()
	var output []byte
	runErr := command.WithPipelineFunc(func(ctx gitcmd.Context) error {
		var err error
		output, err = io.ReadAll(io.LimitReader(reader, maxReviewDiffBytes+1))
		if err == nil && len(output) > maxReviewDiffBytes {
			return ctx.CancelPipeline(nil)
		}
		return err
	}).RunWithStderr(ctx)
	if runErr != nil {
		return nil, fmt.Errorf("publicationDiffOutput: %w", runErr.Unwrap())
	}
	if len(output) > maxReviewDiffBytes {
		return nil, publicationInputError("too_large")
	}
	return output, nil
}

func validatePublicationChanges(ctx context.Context, restricted gitrepo.RepositoryFacade, changes []byte) error {
	if len(changes) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, publicationGitTimeout)
	defer cancel()
	batch, err := git.NewBatch(ctx, restricted)
	if err != nil {
		return err
	}
	defer batch.Close()
	var binaryPaths []string
	for len(changes) > 0 {
		record, next, ok := bytes.Cut(changes, []byte{0})
		if !ok {
			return errors.New("validatePublicationChanges: missing record terminator")
		}
		changes = next
		if bytes.HasPrefix(record, []byte(":")) {
			fields := strings.Fields(string(record))
			path, next, ok := bytes.Cut(changes, []byte{0})
			if len(fields) != 5 || !ok {
				return errors.New("validatePublicationChanges: malformed raw diff record")
			}
			changes = next
			switch fields[1] {
			case "160000":
				return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.publication_gitlink", strconv.QuoteToGraphic(string(path)))
			case "000000":
				continue
			}
			if err := rejectPublicationLFSPointer(batch, fields[3], string(path)); err != nil {
				return err
			}
		} else if path, binary := bytes.CutPrefix(record, []byte("-\t-\t")); binary {
			binaryPaths = append(binaryPaths, strconv.QuoteToGraphic(string(path)))
		}
	}
	if len(binaryPaths) != 0 {
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.publication_binary", strings.Join(binaryPaths, ", "))
	}
	return nil
}

func rejectPublicationLFSPointer(batch git.CatFileBatch, oid, path string) error {
	object, err := batch.QueryInfo(oid)
	if err != nil {
		return err
	}
	if object.Type != string(git.ObjectBlob) {
		return errors.New("rejectPublicationLFSPointer: changed file is missing")
	}
	if object.Size == 0 || object.Size > lfs.MetaFileMaxSize {
		return nil
	}
	_, reader, err := batch.QueryContent(oid)
	if err != nil {
		return err
	}
	data := make([]byte, int(object.Size)+1)
	if _, err := io.ReadFull(reader, data); err != nil {
		return err
	}
	data = data[:object.Size]
	version, _, _ := bytes.Cut(data, []byte{'\n'})
	if string(bytes.TrimSpace(version)) == lfs.MetaFileIdentifier &&
		bytes.Contains(data, []byte("\n"+lfs.MetaFileOidPrefix)) && bytes.Contains(data, []byte("\nsize ")) {
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.publication_lfs", strconv.QuoteToGraphic(path))
	}
	return nil
}

func buildPublicationCandidate(ctx context.Context, repository *repo_model.Repository, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication, patch []byte, expectedTree string) (string, string, func(), error) {
	path, cleanup, err := setting.AppDataTempDir("git-repo-content").MkdirTempRandom("publication-")
	if err != nil {
		return "", "", nil, err
	}
	keep := false
	defer func() {
		if !keep {
			cleanup()
		}
	}()
	temp := gitrepo.RepositoryUnmanaged(path)
	init := gitcmd.NewCommand("init", "--bare", "--template=").
		AddOptionValues("--object-format", repository.ObjectFormatName).WithDir(path)
	fetch := gitcmd.NewCommand("fetch", "--depth=1", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules").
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
