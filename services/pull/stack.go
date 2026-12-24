// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"slices"

	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

type Stack struct {
	Layers  []*issues_model.StackPull
	Partial bool
	Next    *api.PullRequestStackNext
}

func GetStack(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest) (Stack, error) {
	return getStack(ctx, repo, pr, false)
}

// a client can replay the full local chain even when the server only shows its first layers
func GetStackForClient(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest) (Stack, error) {
	return getStack(ctx, repo, pr, true)
}

func getStack(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, localRebase bool) (Stack, error) {
	if pr.HeadRepoID != repo.ID || pr.BaseRepoID != repo.ID || pr.IsAgitFlow() {
		return Stack{}, nil
	}
	var merged *issues_model.PullRequest
	if pr.HasMerged {
		child, found, err := stackChild(ctx, repo, pr)
		if err != nil || !found {
			return Stack{}, err
		}
		merged, pr = pr, child
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return Stack{}, err
	}
	if pr.Issue.IsClosed {
		return Stack{}, nil
	}

	const maxLayers = 16
	pr.BaseRepo = repo
	stack := Stack{Layers: []*issues_model.StackPull{{PullRequest: pr, Title: pr.Issue.Title}}}
	seen := map[int64]bool{pr.ID: true}
	truncatedAbove := false
	for _, towardsBase := range []bool{true, false} {
		current := pr
		for {
			branch := current.HeadBranch
			if towardsBase {
				branch = current.BaseBranch
			}
			if branch == repo.DefaultBranch || branch == "" {
				break
			}
			neighbours, err := issues_model.AdjacentOpenPulls(ctx, current, branch)
			if err != nil {
				return Stack{}, err
			}
			if len(neighbours) == 0 {
				break
			}
			next := neighbours[0]
			if (towardsBase && next.HeadBranch != branch) || (!towardsBase && next.BaseBranch != branch) {
				break
			}
			if len(neighbours) > 1 {
				stack.Partial = true
				break
			}
			if seen[next.ID] {
				return Stack{Partial: true}, nil
			}
			if len(stack.Layers) == maxLayers {
				stack.Partial = true
				truncatedAbove = !towardsBase
				break
			}
			seen[next.ID] = true
			next.BaseRepo = repo
			stack.Layers = append(stack.Layers, next)
			current = next.PullRequest
		}
		if towardsBase {
			slices.Reverse(stack.Layers)
		}
	}
	for i := 1; i < len(stack.Layers); i++ {
		stack.Layers[i].DependsOn = stack.Layers[i-1].Index
	}
	first := stack.Layers[0].PullRequest
	if merged != nil && pr.ID != first.ID {
		return Stack{}, nil
	}
	if !stack.Partial || (localRebase && truncatedAbove && first.BaseBranch == repo.DefaultBranch) {
		parent, found := merged, merged != nil
		if !found || first.BaseBranch == parent.HeadBranch {
			var err error
			parent, found, err = mergedStackParent(ctx, repo, first)
			if err != nil {
				return Stack{}, err
			}
		}
		if merged != nil && (!found || merged.ID != parent.ID) {
			return Stack{}, nil
		}
		if found {
			action, err := stackAfterMerge(ctx, repo, parent, first)
			if err != nil {
				return Stack{}, err
			}
			if action != "" {
				stack.Next = &api.PullRequestStackNext{Action: action, Index: first.Index, Base: parent.BaseBranch, MergedIndex: parent.Index}
			} else if first.BaseBranch == parent.HeadBranch {
				stack.Partial = true
			}
		}
	}
	if len(stack.Layers) == 1 && merged == nil && stack.Next == nil {
		stack.Layers = nil
	} else if !stack.Partial && stack.Next == nil {
		stack.Next = &api.PullRequestStackNext{Action: api.StackReview, Index: first.Index, Base: first.BaseBranch}
	}
	return stack, nil
}

func mergedStackParent(ctx context.Context, repo *repo_model.Repository, child *issues_model.PullRequest) (*issues_model.PullRequest, bool, error) {
	branch := child.BaseBranch
	var change *issues_model.Comment
	if branch == repo.DefaultBranch {
		last, err := issues_model.LastPullTargetChange(ctx, child.IssueID)
		if err != nil || last == nil || last.NewRef != branch {
			return nil, false, err
		}
		change, branch = last, last.OldRef
	}
	parent, err := issues_model.GetLatestPullRequestByHeadInfo(ctx, repo.ID, branch)
	if err != nil || parent == nil || !parent.HasMerged || parent.BaseRepoID != repo.ID || parent.HeadBranch != branch ||
		parent.BaseBranch == child.HeadBranch || parent.MergedCommitID == "" {
		return nil, false, err
	}
	if err := child.LoadIssue(ctx); err != nil {
		return nil, false, err
	}
	if child.Issue.CreatedUnix > parent.MergedUnix {
		return nil, false, nil
	}
	if change == nil {
		adjacent, err := issues_model.AdjacentOpenPulls(ctx, parent, parent.HeadBranch)
		if err != nil || len(adjacent) != 1 || adjacent[0].ID != child.ID {
			return nil, false, err
		}
	} else if parent.BaseBranch != child.BaseBranch || change.CreatedUnix < parent.MergedUnix {
		return nil, false, nil
	}
	return parent, true, nil
}

func stackChild(ctx context.Context, repo *repo_model.Repository, parent *issues_model.PullRequest) (*issues_model.PullRequest, bool, error) {
	if parent.HeadBranch == repo.DefaultBranch || parent.MergedUnix == 0 {
		return nil, false, nil
	}
	adjacent, err := issues_model.AdjacentOpenPulls(ctx, parent, parent.HeadBranch)
	if err != nil {
		return nil, false, err
	}
	if len(adjacent) == 0 {
		child, err := issues_model.RetargetedStackChild(ctx, parent)
		return child, child != nil, err
	}
	if len(adjacent) == 1 && adjacent[0].BaseBranch == parent.HeadBranch {
		return adjacent[0].PullRequest, true, nil
	}
	return nil, false, nil
}

func stackAfterMerge(ctx context.Context, repo *repo_model.Repository, parent, child *issues_model.PullRequest) (api.PullRequestStackAction, error) {
	gitRepo, err := git.OpenRepositoryFromContext(ctx, repo)
	if err != nil {
		return "", err
	}
	defer gitRepo.Close()
	head, err := gitRepo.GetRefCommitID(ctx, parent.GetGitHeadRefName())
	if git.IsErrNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	base, err := gitRepo.GetBranchCommitID(ctx, parent.BaseBranch)
	if git.IsErrNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if base != parent.MergedCommitID {
		if reachable, err := git.IsCommitInBranch(ctx, repo, parent.MergedCommitID, parent.BaseBranch); err != nil || !reachable {
			return "", err
		}
	}

	var action api.PullRequestStackAction
	if child.BaseBranch == parent.HeadBranch {
		target, err := gitRepo.GetBranchCommitID(ctx, child.BaseBranch)
		if git.IsErrNotExist(err) {
			// the push queue moves or closes the child after deletion
			return api.StackWait, nil
		}
		if err != nil || head != target {
			return "", err
		}
		action = api.StackRetarget
	}
	// squash and rebase can leave the original commits in the child's diff
	common, err := git.MergeBase(ctx, repo, base, head)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		return "", err
	}
	if common != head {
		childHead, err := gitRepo.GetRefCommitID(ctx, child.GetGitHeadRefName())
		if git.IsErrNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		common, err = git.MergeBase(ctx, repo, childHead, head)
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			return "", err
		}
		if common == head {
			action = api.StackRebase
		}
	}
	return action, nil
}

type StackRetarget struct {
	MergedIndex int64
	HeadSHA     string
}

func StackRetargetPendingMerge(ctx context.Context, pr *issues_model.PullRequest) (bool, error) {
	entry, err := pull_model.GetMergeQueueEntryByPullID(ctx, pr.ID)
	if err != nil || entry != nil {
		return entry != nil, err
	}
	scheduled, _, err := pull_model.GetScheduledMergeByPullID(ctx, pr.ID)
	return scheduled, err
}

func (expected StackRetarget) check(ctx context.Context, pr *issues_model.PullRequest, target string) error {
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	stack, err := GetStack(ctx, pr.BaseRepo, pr)
	if err != nil {
		return err
	}
	next := stack.Next
	if next == nil || next.Action != api.StackRetarget || next.Index != pr.Index || next.MergedIndex != expected.MergedIndex || next.Base != target {
		return ErrStackChanged
	}
	if pending, err := StackRetargetPendingMerge(ctx, pr); err != nil {
		return err
	} else if pending {
		return ErrStackChanged
	}
	head, err := GetHeadCommitID(ctx, pr)
	if err != nil {
		return err
	}
	if head != expected.HeadSHA {
		return ErrStackChanged
	}
	return nil
}

func ReviewStack(ctx context.Context, layers []*issues_model.StackPull) ([]api.PullRequestStackLayer, error) {
	pulls := make(issues_model.PullRequestList, len(layers))
	for i, layer := range layers {
		pulls[i] = layer.PullRequest
	}
	if _, err := pulls.LoadIssues(ctx); err != nil {
		return nil, err
	}
	result := make([]api.PullRequestStackLayer, 0, len(layers))
	for i, pr := range pulls {
		layer := api.PullRequestStackLayer{
			Index:     pr.Index,
			DependsOn: layers[i].DependsOn,
			Title:     pr.Issue.Title,
			HTMLURL:   pr.Issue.HTMLURL(ctx),
			Base:      pr.BaseBranch,
			Head:      pr.HeadBranch,
			Blockers:  []string{},
		}
		StartPullRequestCheckOnView(ctx, pr)
		r, err := GetReadiness(ctx, pr)
		if errors.Is(err, util.ErrNotExist) {
			layer.Blockers = append(layer.Blockers, "unavailable")
		} else if err != nil {
			return nil, err
		} else {
			layer.HeadSHA = r.HeadSHA
			layer.ChecksState = string(r.ChecksState)
			layer.ReviewDecision = string(r.ReviewDecision)
			layer.Ready = len(r.Blockers) == 0
			for _, blocker := range r.Blockers {
				layer.Blockers = append(layer.Blockers, string(blocker))
			}
		}
		result = append(result, layer)
	}
	return result, nil
}
