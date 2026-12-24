// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/base"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

var errStackRebaseNotAllowed = util.ErrorWrapTranslatable(util.ErrPermissionDenied, "repo.pulls.update_not_allowed")

// RebaseStack moves the open layers after a squash or rebase merge onto the merged target without the merged commits.
// expectedHeads are the layer heads the doer saw, base first. Either every branch moves or none does.
func RebaseStack(ctx context.Context, doer *user_model.User, perm access_model.Permission, pr *issues_model.PullRequest, expectedHeads []string) error {
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	repo := pr.BaseRepo
	stack, err := GetStack(ctx, repo, pr)
	if err != nil {
		return err
	}
	next := stack.Next
	if stack.Partial || next == nil || next.Action != api.StackRebase || len(expectedHeads) != len(stack.Layers) {
		return ErrStackChanged
	}
	parent, err := issues_model.GetPullRequestByIndex(ctx, repo.ID, next.MergedIndex)
	if err != nil {
		return err
	}
	first := stack.Layers[0].PullRequest
	if err := first.LoadIssue(ctx); err != nil {
		return err
	}
	if err := first.Issue.LoadRepo(ctx); err != nil { // ChangeTargetBranch comments through it
		return err
	}
	retarget := first.BaseBranch == parent.HeadBranch
	if retarget && !first.Issue.IsPoster(doer.ID) && !perm.CanWriteIssuesOrPulls(true) {
		return errStackRebaseNotAllowed
	}

	if err := checkStackLayers(ctx, doer, perm, stack.Layers, expectedHeads); err != nil {
		return err
	}
	if retarget {
		if pending, err := StackRetargetPendingMerge(ctx, first); err != nil {
			return err
		} else if pending {
			return ErrRetargetQueuedPull
		}
	}

	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return err
	}
	defer gitRepo.Close()
	upstream, err := gitRepo.GetRefCommitID(ctx, parent.GetGitHeadRefName())
	if err != nil {
		return err
	}
	onto, err := gitRepo.GetBranchCommitID(ctx, next.Base)
	if err != nil {
		return err
	}
	push := gitcmd.NewCommand("push", "--atomic", "--porcelain").AddDynamicArguments(gitrepo.RepoLocalPath(repo.CodeStorageRepo()))
	for i, layer := range stack.Layers {
		committer, signKey := getMergeCommitter(ctx, layer.PullRequest, doer, gitRepo, onto, expectedHeads[i])
		newHead, err := replayCommits(ctx, gitRepo, layer, upstream, expectedHeads[i], onto, committer, signKey)
		if err != nil {
			return err
		}
		ref := git.BranchPrefix + layer.HeadBranch
		push.AddOptionFormat("--force-with-lease=%s:%s", ref, expectedHeads[i])
		push.AddDynamicArguments(newHead + ":" + ref)
		upstream, onto = expectedHeads[i], newHead
	}

	// a dropped connection must not leave the target changed without the push, or the push without its follow-up
	ctx = context.WithoutCancel(ctx)
	// the target changes first, so the push compares approvals with the branch the layer will be reviewed against
	if retarget {
		if err := ChangeTargetBranch(ctx, first, doer, next.Base); err != nil {
			return err
		}
	}
	err = pushStack(ctx, doer, perm, stack.Layers, expectedHeads, gitRepo, push)
	if err != nil && retarget {
		if restoreErr := ChangeTargetBranch(ctx, first, doer, parent.HeadBranch); restoreErr != nil {
			log.Error("RebaseStack: restore the target of %-v: %v", first, restoreErr)
		}
	}
	return err
}

func checkStackLayers(ctx context.Context, doer *user_model.User, perm access_model.Permission, layers []*issues_model.StackPull, expectedHeads []string) error {
	for i, layer := range layers {
		if layer.HeadBranch == layer.BaseRepo.DefaultBranch {
			return errStackRebaseNotAllowed
		}
		allowed, err := CheckUserAllowedToUpdate(ctx, layer.PullRequest, doer, perm)
		if err != nil {
			return err
		}
		if !allowed.RebaseAllowed {
			return errStackRebaseNotAllowed
		}
		if err := issues_model.CheckBranchNotQueuedForMerge(ctx, layer.BaseRepoID, layer.HeadBranch); err != nil {
			return err
		}
		if head, err := GetHeadCommitID(ctx, layer.PullRequest); err != nil {
			return err
		} else if head != expectedHeads[i] {
			return ErrStackChanged
		}
	}
	return nil
}

// pushStack holds every layer's lock, like Update, so no layer merges or updates between the last check and the push
func pushStack(ctx context.Context, doer *user_model.User, perm access_model.Permission, layers []*issues_model.StackPull, expectedHeads []string, gitRepo *git.Repository, push *gitcmd.Command) error {
	for _, layer := range layers {
		release, err := globallock.Lock(ctx, getPullWorkingLockKey(layer.ID))
		if err != nil {
			return err
		}
		defer release()
	}
	if err := checkStackLayers(ctx, doer, perm, layers, expectedHeads); err != nil {
		return err
	}
	repo := layers[0].BaseRepo
	env := repo_module.FullPushingEnvironment(doer, doer, repo, repo.Name, 0, 0)
	if stdout, stderr, runErr := push.WithEnv(env).WithRepo(gitRepo).RunStdString(ctx); runErr != nil {
		output := stdout + stderr
		log.Info("RebaseStack: push refused: %v\n%s", runErr, output)
		switch {
		case strings.Contains(output, "stale info"), strings.Contains(output, "non-fast-forward"):
			return ErrStackChanged
		case strings.Contains(output, "[remote rejected]"):
			return util.ErrorWrapTranslatable(util.ErrPermissionDenied, "repo.pulls.push_rejected")
		}
		return fmt.Errorf("RebaseStack: push: %w\n%s", runErr, output)
	}
	return nil
}

// replayCommits cherry-picks upstream..head onto onto without a work tree, like git replay
func replayCommits(ctx context.Context, gitRepo *git.Repository, layer *issues_model.StackPull, upstream, head, onto string, committer *git.Signature, signKey *git.SigningKey) (string, error) {
	if err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(upstream, head).WithRepo(gitRepo).RunWithStderr(ctx); gitcmd.IsErrorExitCode(err, 1) {
		return "", ErrStackChanged // the layer was rewritten without the one below it
	} else if err != nil {
		return "", fmt.Errorf("replayCommits: %w", err)
	}
	stdout, _, err := gitcmd.NewCommand("rev-list", "--reverse", "--topo-order", "--parents").AddDynamicArguments(head, "^"+upstream).WithRepo(gitRepo).RunStdString(ctx)
	if err != nil {
		return "", fmt.Errorf("replayCommits: %w", err)
	}
	for line := range strings.Lines(stdout) {
		ids := strings.Fields(line)
		if len(ids) != 2 {
			return "", util.ErrorWrapTranslatable(util.ErrUnprocessableContent, "repo.pulls.stack.rebase_merge_commit", layer.Index)
		}
		tree, conflict, _, err := git.MergeTree(ctx, gitRepo, onto, ids[0], ids[1])
		if err != nil {
			return "", err
		}
		if conflict {
			return "", util.ErrorWrapTranslatable(util.ErrConflict, "repo.pulls.stack.rebase_conflict", layer.Index, base.ShortSha(ids[0]))
		}
		ontoCommit, err := gitRepo.GetCommit(ctx, onto)
		if err != nil {
			return "", err
		}
		if ontoCommit.TreeID.String() == tree {
			continue // already in the target, git rebase drops it too
		}
		commit, err := gitRepo.GetCommit(ctx, ids[0])
		if err != nil {
			return "", err
		}
		cmd := gitcmd.NewCommand("commit-tree").AddDynamicArguments(tree).AddArguments("-p").AddDynamicArguments(onto)
		addCommitSigningOptions(cmd, signKey)
		env := append(os.Environ(),
			"GIT_AUTHOR_NAME="+commit.Author.Name,
			"GIT_AUTHOR_EMAIL="+commit.Author.Email,
			"GIT_AUTHOR_DATE="+commit.Author.When.Format(time.RFC3339),
			"GIT_COMMITTER_NAME="+committer.Name,
			"GIT_COMMITTER_EMAIL="+committer.Email,
		)
		newID, _, err := cmd.WithEnv(env).WithRepo(gitRepo).WithStdinBytes([]byte(commit.MessageRaw)).RunStdString(ctx)
		if err != nil {
			return "", fmt.Errorf("replayCommits: commit-tree: %w", err)
		}
		onto = strings.TrimSpace(newID)
	}
	return onto, nil
}

func StackRebaseHeads(layers []api.PullRequestStackLayer, next *api.PullRequestStackNext) []string {
	if next == nil || next.Action != api.StackRebase || slices.ContainsFunc(layers, func(l api.PullRequestStackLayer) bool { return l.HeadSHA == "" }) {
		return nil
	}
	heads := make([]string, len(layers))
	for i, layer := range layers {
		heads[i] = layer.HeadSHA
	}
	return heads
}
