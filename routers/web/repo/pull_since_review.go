// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"slices"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	"gitea.dev/services/context"
	"gitea.dev/services/gitdiff"
)

type sinceReview struct {
	commit    *git.Commit // the reviewed commit, set only when the branch was rewritten after the review
	onlyFiles []string    // nil shows every file
}

// prepareSinceReview handles a range that starts at a commit the doer reviewed and ends at the head.
// After a rebase or force push the reviewed commit isn't in the pull request any more.
func prepareSinceReview(ctx *context.Context, prInfo *pullRequestViewInfo, beforeCommitID, afterCommitID string, beforeCommit *git.Commit) (ret sinceReview) {
	compare := &prInfo.CompareInfo
	if !ctx.IsSigned || afterCommitID != compare.HeadCommitID || beforeCommitID == compare.CompareBase {
		return ret
	}
	reviewed, err := issues_model.HasReviewedCommit(ctx, prInfo.issue.ID, ctx.Doer.ID, beforeCommitID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return ret
	}
	if !reviewed {
		return ret
	}
	ctx.Data["CanSubmitReview"] = true
	// the reviewer picks the commit ID, so an old commit needs the same access as its own page
	if beforeCommit != nil || !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		return ret
	}
	gitRepo := ctx.Repo.GitRepo
	commit, err := gitRepo.GetCommit(ctx, beforeCommitID)
	if err != nil {
		if !git.IsErrNotExist(err) {
			ctx.ServerErrorAuto(err)
		}
		return ret
	}
	onlyFiles, err := filesSinceReview(ctx, gitRepo, compare.CompareBase, beforeCommitID, afterCommitID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return ret
	}
	ctx.Data["SinceRewrittenReview"] = true
	return sinceReview{commit: commit, onlyFiles: onlyFiles}
}

// filesSinceReview leaves out what only the base branch changed: a file counts if the pull request touches it now or touched it at the review
func filesSinceReview(ctx *context.Context, gitRepo *git.Repository, base, reviewed, head string) ([]string, error) {
	inPull, err := gitRepo.GetFilesChangedBetween(ctx, base, head)
	if err != nil {
		return nil, err
	}
	if oldBase, err := git.MergeBase(ctx, gitRepo, base, reviewed); err == nil {
		atReview, err := gitRepo.GetFilesChangedBetween(ctx, oldBase, reviewed)
		if err != nil {
			return nil, err
		}
		inPull = append(inPull, atReview...)
	}
	changed, err := gitRepo.GetFilesChangedBetween(ctx, reviewed, head)
	if err != nil {
		return nil, err
	}
	pullFiles := container.SetOf(inPull...)
	files := make([]string, 0, len(changed))
	for _, name := range changed {
		if pullFiles.Contains(name) {
			files = append(files, name)
		}
	}
	return files, nil
}

func (s sinceReview) filterTree(tree *gitdiff.DiffTree) {
	if s.onlyFiles == nil {
		return
	}
	files := container.SetOf(s.onlyFiles...)
	tree.Files = slices.DeleteFunc(tree.Files, func(f *gitdiff.DiffTreeRecord) bool {
		return !files.Contains(f.HeadPath) && !files.Contains(f.BasePath)
	})
}

// reviewedCommitState says why the reviewed commit isn't in the commit list: "rewritten" can still be compared, "gone" can't
func reviewedCommitState(ctx *context.Context, commitID string) (string, error) {
	if !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		return "gone", nil
	}
	if _, err := ctx.Repo.GitRepo.GetCommit(ctx, commitID); err != nil {
		if git.IsErrNotExist(err) {
			return "gone", nil
		}
		return "", err
	}
	return "rewritten", nil
}
