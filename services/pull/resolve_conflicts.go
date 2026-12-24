// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// ConflictRefusal says why a conflict can't be resolved in the browser, it is a part of a locale key.
type ConflictRefusal string

const (
	ConflictRefusalSubmodule ConflictRefusal = "submodule"
	ConflictRefusalSymlink   ConflictRefusal = "symlink"
	ConflictRefusalRenamed   ConflictRefusal = "renamed"
	ConflictRefusalDeleted   ConflictRefusal = "deleted"
	ConflictRefusalMode      ConflictRefusal = "mode"
	ConflictRefusalLFS       ConflictRefusal = "lfs"
	ConflictRefusalLarge     ConflictRefusal = "large"
	ConflictRefusalBinary    ConflictRefusal = "binary"
	ConflictRefusalNewlines  ConflictRefusal = "newlines"
	ConflictRefusalMarkers   ConflictRefusal = "markers"
)

type ConflictFile struct {
	Path     string
	Refusal  ConflictRefusal       // empty if the file can be resolved in the browser
	Segments []git.ConflictSegment // always with "\n" line endings
	crlf     bool
}

type Conflicts struct {
	HeadCommitID string
	BaseCommitID string
	Files        []*ConflictFile
	Refused      []*ConflictFile // the files with a refusal
	treeID       string
}

var (
	ErrConflictsMoved      = errors.New("a branch got new commits")
	ErrConflictsIncomplete = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.conflicts.incomplete")
	ErrConflictsTooLarge   = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.conflicts.too_large")
)

// ConflictedFilesBetween runs the conflict check of a pull request before there is one. The repository must have both commits.
func ConflictedFilesBetween(ctx context.Context, repo *repo_model.Repository, baseCommitID, headCommitID string) (conflicted bool, files []string, err error) {
	pr := &issues_model.PullRequest{BaseRepoID: repo.ID, BaseRepo: repo, HeadCommitID: headCommitID}
	conflicted, err = checkConflictsMergeTree(ctx, pr, baseCommitID)
	return conflicted, pr.ConflictedFiles, err
}

// GetConflicts returns nil if git can merge the base branch into the head branch by itself.
func GetConflicts(ctx context.Context, pr *issues_model.PullRequest) (*Conflicts, error) {
	headCommitID, baseCommitID, err := conflictingCommits(ctx, pr)
	if err != nil {
		return nil, fmt.Errorf("GetConflicts: %w", err)
	}
	gitRepo, err := git.OpenRepository(ctx, pr.BaseRepo)
	if err != nil {
		return nil, fmt.Errorf("GetConflicts: %w", err)
	}
	defer gitRepo.Close()
	if !pr.IsSameRepo() && !gitRepo.IsReferenceExist(ctx, headCommitID) {
		return nil, ErrConflictsMoved // the push to the fork isn't synchronized yet
	}
	return readConflicts(ctx, gitRepo, headCommitID, baseCommitID)
}

func conflictingCommits(ctx context.Context, pr *issues_model.PullRequest) (headCommitID, baseCommitID string, err error) {
	if headCommitID, err = GetHeadCommitID(ctx, pr); err != nil {
		return "", "", err
	}
	baseCommitID, err = git.GetFullCommitID(ctx, pr.BaseRepo, git.BranchPrefix+pr.BaseBranch)
	return headCommitID, baseCommitID, err
}

func readConflicts(ctx context.Context, gitRepo *git.Repository, headCommitID, baseCommitID string) (*Conflicts, error) {
	merged, err := git.MergeTreeConflicts(ctx, gitRepo, headCommitID, baseCommitID)
	if err != nil || merged == nil {
		return nil, err
	}
	conflicts := &Conflicts{HeadCommitID: headCommitID, BaseCommitID: baseCommitID, treeID: merged.TreeID}
	tree, err := gitRepo.GetTree(ctx, merged.TreeID)
	if err != nil {
		return nil, fmt.Errorf("readConflicts: %w", err)
	}
	sizeLeft := setting.UI.MaxDisplayFileSize
	for _, mergedFile := range merged.Files {
		file := &ConflictFile{Path: mergedFile.Path, Refusal: refuseConflictKind(mergedFile)}
		if file.Refusal == "" {
			if err := file.read(ctx, gitRepo, tree, mergedFile, headCommitID, baseCommitID, &sizeLeft); err != nil {
				return nil, fmt.Errorf("readConflicts: %w", err)
			}
		}
		conflicts.Files = append(conflicts.Files, file)
	}
	if len(merged.OtherKinds) > 0 || len(merged.Files) == 0 { // git only reports these for renamed directories
		conflicts.Files = append(conflicts.Files, &ConflictFile{Refusal: ConflictRefusalRenamed})
	}
	for _, file := range conflicts.Files {
		if file.Refusal != "" {
			file.Segments = nil
			conflicts.Refused = append(conflicts.Refused, file)
		}
	}
	return conflicts, nil
}

func refuseConflictKind(file *git.MergeConflictFile) ConflictRefusal {
	hasKind := func(words ...string) bool {
		return slices.ContainsFunc(file.Kinds, func(kind string) bool {
			return strings.HasPrefix(kind, "CONFLICT") && slices.ContainsFunc(words, func(word string) bool { return strings.Contains(kind, word) })
		})
	}
	stages := slices.DeleteFunc([]*git.MergeConflictStage{file.Base, file.Ours, file.Theirs}, func(stage *git.MergeConflictStage) bool { return stage == nil })
	switch {
	case slices.ContainsFunc(stages, func(stage *git.MergeConflictStage) bool { return stage.Mode.IsSubModule() }):
		return ConflictRefusalSubmodule
	case slices.ContainsFunc(stages, func(stage *git.MergeConflictStage) bool { return stage.Mode.IsLink() }):
		return ConflictRefusalSymlink
	case hasKind("rename", "location"):
		return ConflictRefusalRenamed
	case hasKind("file/directory", "distinct"):
		return ConflictRefusalMode
	case file.Ours == nil || file.Theirs == nil:
		return ConflictRefusalDeleted
	case file.Base == nil && file.Ours.Mode != file.Theirs.Mode:
		return ConflictRefusalMode
	case hasKind("binary"):
		return ConflictRefusalBinary
	}
	return ""
}

func (file *ConflictFile) read(ctx context.Context, gitRepo *git.Repository, tree *git.Tree, merged *git.MergeConflictFile, headCommitID, baseCommitID string, sizeLeft *int64) error {
	for _, stage := range []*git.MergeConflictStage{merged.Ours, merged.Theirs} {
		blob, err := gitRepo.GetBlob(stage.ObjectID)
		if err != nil {
			return err
		}
		content, err := blob.GetBlobBytes(ctx, lfs.MetaFileMaxSize)
		if err != nil {
			return err
		}
		if pointer, _ := lfs.ReadPointerFromBuffer(content); pointer.IsValid() {
			file.Refusal = ConflictRefusalLFS
			return nil
		}
	}

	blob, err := tree.GetBlobByPath(ctx, gitRepo, merged.Path)
	if err != nil {
		return err
	}
	if *sizeLeft -= blob.Size(ctx); *sizeLeft < 0 {
		file.Refusal = ConflictRefusalLarge
		return nil
	}
	content, err := blob.GetBlobContent(ctx, setting.UI.MaxDisplayFileSize)
	if err != nil {
		return err
	}
	if !utf8.ValidString(content) || strings.Contains(content, "\x00") {
		file.Refusal = ConflictRefusalBinary
		return nil
	}
	segments, renamed, err := git.ParseConflictMarkers(content, headCommitID, baseCommitID)
	switch {
	case errors.Is(err, git.ErrAmbiguousConflict):
		file.Refusal = ConflictRefusalMarkers
	case renamed:
		file.Refusal = ConflictRefusalRenamed
	case len(segments) == 0: // attributes can make git treat a text file as binary
		file.Refusal = ConflictRefusalBinary
	default:
		var texts []*string
		for i := range segments {
			texts = append(texts, &segments[i].Text, &segments[i].Ours, &segments[i].Theirs)
		}
		numCRLF, numLF, numCR := 0, 0, 0
		for _, text := range texts {
			numCRLF += strings.Count(*text, "\r\n")
			numLF += strings.Count(*text, "\n")
			numCR += strings.Count(*text, "\r")
		}
		if numCR != numCRLF || numCRLF != 0 && numCRLF != numLF { // an editor would change lines nobody touched
			file.Refusal = ConflictRefusalNewlines
			return nil
		}
		if file.crlf = numCRLF != 0; file.crlf {
			for _, text := range texts {
				*text = strings.ReplaceAll(*text, "\r\n", "\n")
			}
		}
		file.Segments = segments
	}
	return nil
}

type ResolveConflictsOptions struct {
	HeadCommitID string // the commits whose conflicts the user saw
	BaseCommitID string
	Files        map[string]string // content by path, with "\n" line endings
	Message      string
}

// ResolveConflicts merges the base branch into the head branch like "git merge" with the given files does. The caller must check CheckUserAllowedToUpdate.
func ResolveConflicts(pr *issues_model.PullRequest, doer *user_model.User, opts ResolveConflictsOptions) error {
	ctx := graceful.GetManager().HammerContext() // don't abort the git operation even if the user's request is canceled
	if err := issues_model.CheckBranchNotQueuedForMerge(ctx, pr.HeadRepoID, pr.HeadBranch); err != nil {
		return err
	}
	releaser, err := globallock.Lock(ctx, getPullWorkingLockKey(pr.ID))
	if err != nil {
		return fmt.Errorf("ResolveConflicts: %w", err)
	}
	defer releaser()

	headCommitID, baseCommitID, err := conflictingCommits(ctx, pr)
	if err != nil {
		return fmt.Errorf("ResolveConflicts: %w", err)
	}
	if headCommitID != opts.HeadCommitID || baseCommitID != opts.BaseCommitID {
		return ErrConflictsMoved
	}

	headGitRepo, err := git.OpenRepository(ctx, pr.HeadRepo)
	if err != nil {
		return fmt.Errorf("ResolveConflicts: %w", err)
	}
	defer headGitRepo.Close()
	if !pr.IsSameRepo() && !headGitRepo.IsReferenceExist(ctx, baseCommitID) {
		if err := git.FetchRemoteTempCommit(ctx, pr.HeadRepo, pr.BaseRepo, baseCommitID); err != nil {
			return fmt.Errorf("ResolveConflicts: %w", err)
		}
	}

	conflicts, err := readConflicts(ctx, headGitRepo, headCommitID, baseCommitID)
	if err != nil {
		return fmt.Errorf("ResolveConflicts: %w", err)
	}
	files, err := conflicts.resolvedFiles(opts.Files)
	if err != nil {
		return err
	}
	treeID, err := git.WriteTreeWithFiles(ctx, headGitRepo, conflicts.treeID, files)
	if err != nil {
		return fmt.Errorf("ResolveConflicts: %w", err)
	}

	// a merge in the other direction, see Update. Without an ID the hooks check it like any other commit from the web
	reversePR := &issues_model.PullRequest{
		HeadRepoID: pr.BaseRepoID,
		HeadRepo:   pr.BaseRepo,
		HeadBranch: pr.BaseBranch,

		BaseRepoID: pr.HeadRepoID,
		BaseRepo:   pr.HeadRepo,
		BaseBranch: pr.HeadBranch,
	}
	committer, signKey := getMergeCommitter(ctx, reversePR, doer, headGitRepo, headCommitID, baseCommitID)
	mergeCommitID, err := git.CommitTree(ctx, pr.HeadRepo, doer.NewGitSig(), committer, treeID, git.CommitTreeOpts{
		Parents:   []string{headCommitID, baseCommitID},
		Message:   opts.Message,
		Key:       signKey,
		NoGPGSign: signKey == nil,
	})
	if err != nil {
		return fmt.Errorf("ResolveConflicts: %w", err)
	}
	if _, err := pushMergeCommit(ctx, reversePR, doer, pr.HeadRepo, mergeCommitID.String(), headCommitID, mergeAndPushOptions{}); git.IsErrPushOutOfDate(err) {
		return ErrConflictsMoved
	} else if err != nil {
		return err
	}

	if err := syncCommitDivergence(ctx, pr); err != nil { // the push hook moved the head ref, the page shouldn't offer an update again
		log.Error("syncCommitDivergence %-v: %v", pr, err)
	}
	releaser()                                // the check takes the same lock
	StartPullRequestCheckImmediately(ctx, pr) // the page opens before the push is processed and would still show the old conflict
	return nil
}

// resolvedFiles checks that the user decided about exactly the conflicting files, and gives them their line endings back.
func (conflicts *Conflicts) resolvedFiles(resolved map[string]string) (map[string]string, error) {
	if conflicts == nil || len(conflicts.Refused) > 0 || len(resolved) != len(conflicts.Files) {
		return nil, ErrConflictsIncomplete
	}
	files := make(map[string]string, len(resolved))
	var size int64
	for _, file := range conflicts.Files {
		content, ok := resolved[file.Path]
		if !ok || strings.ContainsAny(content, "\x00\r") {
			return nil, ErrConflictsIncomplete
		}
		if size += int64(len(content)); size > setting.UI.MaxDisplayFileSize {
			return nil, ErrConflictsTooLarge
		}
		if file.crlf {
			content = strings.ReplaceAll(content, "\n", "\r\n")
		}
		files[file.Path] = content
	}
	return files, nil
}
