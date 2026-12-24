// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	pull_service "gitea.dev/services/pull"

	"github.com/google/go-github/v93/github"
)

var (
	errHeadMismatch = errors.New("the open pull request and its local branch point to different commits")
	errNotArrived   = errors.New("the head commit of the pull request has not arrived yet")
	errRefMoved     = errors.New("the pull request moved here meanwhile, the next sync looks again")
)

// setBranches reports whether GitHub's base or head branch is another one than before
func (im *importer) setBranches(pr *issues_model.PullRequest, pull *github.PullRequest) bool {
	base, head, flow := pull.GetBase().GetRef(), pull.GetHead().GetRef(), issues_model.PullRequestFlowGithub
	if pull.GetHead().GetRepo().GetID() != pull.GetBase().GetRepo().GetID() {
		// a fork's branch exists only as GitHub's pull request ref, Actions treats such heads as untrusted
		head, flow = pull.GetHead().GetLabel(), issues_model.PullRequestFlowAGit
	}
	if pr.BaseBranch == base && pr.HeadBranch == head && pr.Flow == flow {
		return false
	}
	pr.BaseBranch, pr.HeadBranch, pr.Flow = base, head, flow
	return true
}

func (im *importer) setMerged(ctx context.Context, pr *issues_model.PullRequest, pull *github.PullRequest) (err error) {
	pr.HasMerged = true
	pr.MergedUnix = timeutil.TimeStamp(pull.GetMergedAt().Unix())
	pr.MergedCommitID = pull.GetMergeCommitSHA()
	pr.MergerID, _, _, err = im.author(ctx, pull.MergedBy)
	return err
}

func (im *importer) insertPull(ctx context.Context, issue *issues_model.Issue, pull *github.PullRequest) error {
	pr := &issues_model.PullRequest{
		HeadRepoID: im.repo.ID,
		BaseRepoID: im.repo.ID,
		Index:      issue.Index,
		Status:     issues_model.PullRequestStatusChecking,
		Issue:      issue,
	}
	im.setBranches(pr, pull)
	if pull.GetMerged() {
		if err := im.setMerged(ctx, pr, pull); err != nil {
			return err
		}
	}
	if _, err := im.updatePullHead(ctx, pr, pull); err != nil {
		return err
	}
	return issues_model.InsertPullRequests(ctx, pr)
}

// a new pull can start at the local tip. Keep GitHub's checks apart until the heads agree
func (im *importer) updatePullHead(ctx context.Context, pr *issues_model.PullRequest, pull *github.PullRequest) (moved bool, err error) {
	head := pull.GetHead().GetSHA()
	if !im.repo.IsMirror && pr.Flow == issues_model.PullRequestFlowGithub && pull.GetState() == "open" {
		if tip := revParse(ctx, im.repo, git.BranchPrefix+pr.HeadBranch); tip != "" && tip != head {
			if pr.ID != 0 {
				return false, errHeadMismatch
			}
			head = tip
		}
	}
	if !im.repo.IsMirror && revParse(ctx, im.repo, head) == "" {
		return false, errNotArrived
	}
	if current := revParse(ctx, im.repo, pr.GetGitHeadRefName()); current != head && !im.repo.IsMirror { // a mirror fetches refs/pull/* from GitHub itself
		expect := current
		if expect == "" {
			expect = git.ObjectFormatFromName(im.repo.ObjectFormatName).EmptyObjectID().String()
		}
		if _, _, err := gitcmd.NewCommand("update-ref").AddDynamicArguments(pr.GetGitHeadRefName(), head, expect).WithRepo(im.repo).RunStdString(ctx); err != nil {
			if revParse(ctx, im.repo, pr.GetGitHeadRefName()) != head {
				return false, errRefMoved
			}
		}
		moved = true
	}
	base := git.BranchPrefix + pr.BaseBranch
	if pull.GetMerged() {
		base = pull.GetBase().GetSHA() // the branch has the merge by now, this is where it was before
	}
	if mergeBase, err := git.MergeBase(ctx, im.repo, base, head); err == nil && (mergeBase != head || pr.MergeBase == "") {
		pr.MergeBase = mergeBase
	}
	return moved, nil
}

// applyPull brings the pull request here in line with GitHub's. A merge is never taken back, a pull request that was
// merged here stays merged when GitHub still has it open.
func (im *importer) applyPull(ctx context.Context, pr *issues_model.PullRequest, pull *github.PullRequest) error {
	if err := repo_model.SaveGitHubPull(ctx, &repo_model.GitHubPull{
		PullID: pr.ID, RepoID: im.repo.ID, Draft: pull.GetDraft(), MergeableState: pull.GetMergeableState(),
		StackNumber: pull.GetStack().GetNumber(), StackPosition: pull.GetStack().GetPosition(),
	}); err != nil {
		return err
	}
	if pr.HasMerged && !pull.GetMerged() {
		return nil
	}
	mergeBase := pr.MergeBase
	retargeted := im.setBranches(pr, pull)
	moved, err := im.updatePullHead(ctx, pr, pull)
	if err != nil {
		return err
	}
	cols := []string{"base_branch", "head_branch", "flow", "merge_base"}
	if pull.GetMerged() {
		landed := !pr.HasMerged
		if err := im.setMerged(ctx, pr, pull); err != nil {
			return err
		}
		if err := pr.UpdateCols(ctx, append(cols, "has_merged", "merged_unix", "merged_commit_id", "merger_id")...); err != nil {
			return err
		}
		if landed && revParse(ctx, im.repo, pr.MergedCommitID) == "" {
			*im.again = true // it was merged after this run read the branches
		}
		return repo_model.DeleteGitHubMerge(ctx, pr.ID)
	}
	if moved {
		if err := repo_model.ForgetFailedGitHubMerge(ctx, pr.ID); err != nil {
			return err
		}
	}
	if !retargeted && !moved && pr.MergeBase == mergeBase && !pr.IsChecking() {
		return nil
	}
	if _, err := pr.UpdateColsIfNotMerged(ctx, cols...); err != nil {
		return err
	}
	if moved && pr.Flow == issues_model.PullRequestFlowAGit { // branches of this repository were handled when they moved
		pr.BaseRepo, pr.HeadRepo = im.repo, im.repo
		if err := pull_service.MarkReviewsAsStale(ctx, user_model.NewActionsUser(), pr); err != nil {
			return err
		}
		if err := pull_service.MarkReviewsAsNotStale(ctx, pr); err != nil {
			return err
		}
	}
	pull_service.StartPullRequestCheckImmediately(ctx, pr)
	return nil
}

func (im *importer) getPull(ctx context.Context, number int) (*github.PullRequest, error) {
	pull, _, err := im.client.PullRequests.Get(ctx, im.s.Owner, im.s.Name, number)
	return pull, classify(err)
}

func linePrefix(path string, line int64) string {
	if line == 0 { // about the whole file
		return fmt.Sprintf("Comment on `%s`:\n\n", util.PathJoinRel(path))
	}
	return fmt.Sprintf("Comment on `%s` line %d:\n\n", util.PathJoinRel(path), line)
}

func (im *importer) importPull(ctx context.Context, issue *issues_model.Issue, number int, since timeutil.TimeStamp) error {
	pr, err := issues_model.GetPullRequestByIssueIDWithNoAttributes(ctx, issue.ID)
	if err != nil {
		return err
	}
	pull, err := im.getPull(ctx, number)
	if err != nil {
		return err
	}
	if err := im.applyPull(ctx, pr, pull); err != nil {
		// importChecks retries mapped open heads independently of the issue cursor
		retry := !issue.IsClosed && !pr.HasMerged && pull.GetState() == "open"
		if !retry || !(errors.Is(err, errHeadMismatch) || errors.Is(err, errNotArrived) || errors.Is(err, errRefMoved)) {
			return err
		}
	}
	if err := im.importReviews(ctx, issue, number); err != nil {
		return err
	}
	if err := im.importRequests(ctx, issue, pull); err != nil {
		return err
	}
	opts := &github.PullRequestListCommentsOptions{Sort: "created", Direction: "asc", ListOptions: github.ListOptions{PerPage: perPage}}
	if since > 0 {
		opts.Since = since.Add(-1).AsTime()
	}
	for {
		comments, resp, err := im.client.PullRequests.ListComments(ctx, im.s.Owner, im.s.Name, number, opts)
		if err != nil {
			return classify(err)
		}
		for _, gc := range comments {
			// the line it was written on, GitHub drops the current one once the comment is outdated
			prefix := linePrefix(gc.GetPath(), int64(cmp.Or(gc.GetOriginalLine(), gc.GetLine())))
			if err := im.importComment(ctx, issue, repo_model.GitHubItemCode, gc.GetID(), gc.GetUser(), prefix, gc.GetBody(), gc.GetCreatedAt().Time, gc.GetUpdatedAt().Time); err != nil {
				return err
			}
		}
		if resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}
