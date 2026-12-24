// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"fmt"

	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// CreateSquashCandidate squashes headCommitID of pr onto baseCommitID and stores the commit at ref of the base repository.
// No branch moves, the commit is there to be tested and then published as it is.
func CreateSquashCandidate(ctx context.Context, pr *issues_model.PullRequest, doer *user_model.User, headCommitID, baseCommitID, message, ref string) (string, error) {
	mergeCtx, cancel, err := createTemporaryRepoForMerge(ctx, pr, doer, headCommitID, baseCommitID)
	if IsErrSHADoesNotMatch(err) {
		return "", util.NewInvalidArgumentErrorf("The private branch changed in the meantime. Try again.")
	} else if err != nil {
		return "", err
	}
	defer cancel()
	if err := doMergeStyleSquash(mergeCtx, message); err != nil {
		switch {
		case IsErrMergeConflicts(err) || IsErrMergeUnrelatedHistories(err):
			return "", util.NewInvalidArgumentErrorf("The private branch conflicts with %s. Merge %s into it and push, then try again.", pr.BaseBranch, pr.BaseBranch)
		case gitcmd.IsErrorExitCode(err, 1) || errors.Is(err, util.ErrInvalidArgument):
			log.Error("CreateSquashCandidate %-v: %v", pr, err)
			return "", util.NewInvalidArgumentErrorf("Git could not make the commit. Check the message.")
		}
		return "", err
	}
	commitID, err := git.GetFullCommitID(ctx, mergeCtx.tmpRepo, tmpRepoBaseBranch)
	if err != nil {
		return "", fmt.Errorf("CreateSquashCandidate: %w", err)
	}
	changed := gitcmd.NewCommand("diff", "--quiet").AddDynamicArguments(baseCommitID, commitID).WithRepo(mergeCtx.tmpRepo).RunWithStderr(ctx)
	if changed == nil {
		return "", util.NewInvalidArgumentErrorf("There is nothing to publish, %s already has these changes.", pr.BaseBranch)
	} else if !gitcmd.IsErrorExitCode(changed, 1) {
		return "", fmt.Errorf("CreateSquashCandidate: %w", changed)
	}
	if setting.LFS.StartServer {
		if err := LFSPush(ctx, mergeCtx.tmpRepo, commitID, baseCommitID, pr); err != nil {
			return "", err
		}
	}
	if err := git.FetchRemoteCommitUpdateRef(ctx, pr.BaseRepo, mergeCtx.tmpRepo, git.BranchPrefix+tmpRepoBaseBranch, ref); err != nil {
		return "", fmt.Errorf("CreateSquashCandidate: %w", err)
	}
	return commitID, nil
}

// DefaultSquashTrailers keeps the credit of everyone whose commits a squash of pr swallows.
func DefaultSquashTrailers(ctx context.Context, pr *issues_model.PullRequest) (string, error) {
	gitRepo, err := git.OpenRepository(ctx, pr.HeadRepo)
	if err != nil {
		return "", err
	}
	defer gitRepo.Close()
	head, base := git.RefNameFromBranch(pr.HeadBranch), git.RefNameFromCommit(pr.MergeBase)
	commits, err := gitRepo.CommitsBetween(ctx, head, base, -1)
	if err != nil {
		return "", err
	}
	return buildSquashMergeCommitMessages("", collectSquashMergeCommitCoAuthors(ctx, gitRepo, pr, head, base, -1, commits)), nil
}
