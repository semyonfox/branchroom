// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	"context"
	"errors"
	"fmt"

	audit_model "gitea.dev/models/audit"
	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/private"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	pull_service "gitea.dev/services/pull"
	"gitea.dev/services/pullpush"
	repo_service "gitea.dev/services/repository"
)

func postReceiveCollectPushUpdates(opts *ReceiveOptions) []*repo_module.PushUpdateOptions {
	updates := make([]*repo_module.PushUpdateOptions, 0, len(opts.OldCommitIDs))
	for i := range opts.OldCommitIDs {
		refFullName := opts.RefFullNames[i]

		// Only trigger activity updates for changes to branches or
		// tags.  Updates to other refs (eg, refs/notes, refs/changes,
		// or other less-standard refs spaces are ignored since there
		// may be a very large number of them).
		if refFullName.IsBranch() || refFullName.IsTag() {
			option := &repo_module.PushUpdateOptions{
				RefFullName:     refFullName,
				OldCommitID:     opts.OldCommitIDs[i],
				NewCommitID:     opts.NewCommitIDs[i],
				PusherID:        opts.UserID,
				UserExtDoerData: opts.UserExtDoerData,
				PusherName:      opts.UserName,
				RepoUserName:    opts.Repo.OwnerName,
				RepoName:        opts.Repo.Name,
			}
			updates = append(updates, option)
		}
	}
	return updates
}

func postReceiveSyncDatabaseBranches(ctx context.Context, opts *ReceiveOptions, updates []*repo_module.PushUpdateOptions) {
	branchNames := make([]string, 0, len(updates))
	for _, update := range updates {
		if !update.RefFullName.IsBranch() {
			continue
		}
		branchNames = append(branchNames, update.RefFullName.BranchName())
		if !update.IsDelRef() {
			pull_service.UpdatePullsRefs(ctx, opts.Doer, opts.Repo, update.RefFullName.BranchName(), opts.PullRequestID)
		}
	}

	if len(branchNames) == 0 {
		return
	}

	if err := repo_service.SyncBranchesToDB(ctx, opts.Repo, opts.UserID, opts.GitRepo, branchNames); err != nil {
		log.Error("failed to sync branch to DB: %v", err)
	}
}

// PostReceive updates the database and services for the received refs, and returns what the pull request push options did.
// The refs are already updated, so errors are only logged.
func PostReceive(ctx context.Context, opts *ReceiveOptions) []private.HookPostReceiveBranchResult {
	updates := postReceiveCollectPushUpdates(opts)
	postReceiveRecordPush(ctx, opts)
	postReceiveUpdateRepoByOptions(ctx, opts) // push options are only honored while the repo is still empty
	postReceiveSyncDatabaseBranches(ctx, opts, updates)

	if len(opts.PullRequestPushOptions) > 0 {
		return postReceivePullRequestOptions(ctx, opts, updates)
	}
	postReceiveQueueUpdates(updates...)
	return nil
}

func postReceiveRecordPush(ctx context.Context, opts *ReceiveOptions) {
	for i, ref := range opts.RefFullNames {
		if err := branchroom_model.RecordPushReceipt(ctx, opts.UserExtDoerData, opts.Repo.ID, string(ref), opts.OldCommitIDs[i], opts.NewCommitIDs[i]); err != nil {
			log.Error("record agent push receipt: %v", err)
		}
		audit.RecordAs(ctx, opts.Doer, audit_model.RepositoryGitPush, opts.Repo,
			"ref", string(ref), "old_commit", opts.OldCommitIDs[i], "new_commit", opts.NewCommitIDs[i])
	}
}

// postReceiveQueueUpdates handles async updates (e.g.: notification, cache management, repo update time, etc.)
func postReceiveQueueUpdates(updates ...*repo_module.PushUpdateOptions) {
	if err := repo_service.PushUpdates(updates...); err != nil {
		log.Error("failed to push updates: %v", err)
	}
}

// same limit as GitLab, so a push of many branches can't open a PR for each inside the hook
const maxPullRequestOptionBranches = 10

func postReceivePullRequestOptions(ctx context.Context, receiveOpts *ReceiveOptions, updates []*repo_module.PushUpdateOptions) []private.HookPostReceiveBranchResult {
	opts, warnings := private.ParsePullRequestPushOptions(receiveOpts.PullRequestPushOptions)
	var results []private.HookPostReceiveBranchResult
	if len(warnings) > 0 {
		results = append(results, private.HookPostReceiveBranchResult{PushOptionMessages: warnings})
	}
	if !opts.Create && opts.Target == "" && opts.Title == nil && opts.Description == nil && !opts.Draft && len(opts.Labels) == 0 && !opts.AutoMerge && !opts.RemoveSourceBranch {
		postReceiveQueueUpdates(updates...)
		return results
	}
	var branches, otherRefs []*repo_module.PushUpdateOptions
	for _, update := range updates {
		if update.RefFullName.IsBranch() && !update.IsDelRef() {
			branches = append(branches, update)
		} else {
			otherRefs = append(otherRefs, update)
		}
	}
	postReceiveQueueUpdates(otherRefs...)
	if len(branches) > maxPullRequestOptionBranches {
		postReceiveQueueUpdates(branches...)
		return append(results, private.HookPostReceiveBranchResult{PushOptionMessages: []string{
			fmt.Sprintf("Pull request options were ignored: they apply to at most %d branches per push.", maxPullRequestOptionBranches),
		}})
	}
	for _, update := range branches {
		if messages := postReceiveApplyPullRequestOptions(ctx, receiveOpts, update, opts); len(messages) > 0 {
			results = append(results, private.HookPostReceiveBranchResult{Branch: update.RefName(), PushOptionMessages: messages})
		}
	}
	if len(results) == 0 {
		results = append(results, private.HookPostReceiveBranchResult{PushOptionMessages: []string{"Pull request options require a branch update."}})
	}
	return results
}

func postReceiveApplyPullRequestOptions(ctx context.Context, receiveOpts *ReceiveOptions, update *repo_module.PushUpdateOptions, opts private.PullRequestPushOptions) (messages []string) {
	defer postReceiveQueueUpdates(update)
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Error("apply pull request push options to %s:%s: %v\n%s", update.RepoFullName(), update.RefName(), recovered, log.Stack(2))
			messages = []string{"Could not apply pull request options."}
		}
	}()
	return pullpush.Apply(ctx, receiveOpts.Repo, receiveOpts.GitRepo, receiveOpts.Permission, receiveOpts.Doer, update, opts)
}

func postReceiveUpdateRepoByOptions(ctx context.Context, opts *ReceiveOptions) {
	repo := opts.Repo
	isPrivate := opts.GitPushOptions.Bool(private.GitPushOptionRepoPrivate)
	isTemplate := opts.GitPushOptions.Bool(private.GitPushOptionRepoTemplate)
	// Handle Push Options
	if !isPrivate.Has() && !isTemplate.Has() {
		return
	}

	if !opts.Permission.IsAdmin() {
		return
	}

	// Only honor these options while the repo is still empty (the push-to-create
	// case). On a populated repo a bare "git push -o repo.private=..." would
	// silently flip visibility, bypassing the audit log, webhooks and notifications.
	if !repo.IsEmpty {
		return
	}

	// The repo is empty and being initialized by this push, so there is no
	// dependent state (webhooks, notifications, visibility fan-out) to reconcile
	// yet; setting the flags directly is sufficient in this push-to-create case.
	if isPrivate.Has() && repo.IsPrivate != isPrivate.Value() &&
		(isPrivate.Value() || setting.CanMakeRepoPublic(opts.Doer.IsAdmin)) {
		repo.IsPrivate = isPrivate.Value()
		if err := repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "is_private"); err != nil {
			log.Error("failed to update repo is_private: %v", err)
		} else {
			audit.RecordAs(ctx, opts.Doer, audit_model.RepositoryVisibility, repo, "visibility", repo.IsPrivate)
		}
	}
	if isTemplate.Has() && repo.IsTemplate != isTemplate.Value() {
		repo.IsTemplate = isTemplate.Value()
		if err := repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "is_template"); err != nil {
			log.Error("failed to update repo is_template: %v", err)
		}
	}
}

// PullRequestLinks returns the links to create or view a pull request for the pushed branches.
// wasEmpty is whether the repository was empty before the push.
func PullRequestLinks(ctx context.Context, opts *ReceiveOptions, wasEmpty bool) (*private.HookPostReceiveResult, error) {
	repo := opts.Repo
	if wasEmpty && !repo.IsFork {
		return &private.HookPostReceiveResult{}, nil
	}
	results := make([]private.HookPostReceiveBranchResult, 0, len(opts.OldCommitIDs))
	baseRepo := repo
	if repo.IsFork {
		if err := repo.GetBaseRepo(ctx); err != nil {
			return nil, fmt.Errorf("failed to load base repo: %v", err)
		}
		if repo.BaseRepo.AllowsPulls(ctx) {
			baseRepo = repo.BaseRepo
		}
	}

	if !baseRepo.AllowsPulls(ctx) {
		// We can stop there's no need to go any further
		return &private.HookPostReceiveResult{}, nil
	}

	// Now handle the pull request notification trailers
	for i := range opts.OldCommitIDs {
		refFullName := opts.RefFullNames[i]
		newCommitID := opts.NewCommitIDs[i]

		// If we've pushed a branch (and not deleted it)
		if !git.IsEmptyObjectID(newCommitID) && refFullName.IsBranch() {
			branch := refFullName.BranchName()

			if branch == baseRepo.DefaultBranch && !repo.IsFork {
				// If our branch is the default branch of an unforked repo - there's no PR to create or refer to
				results = append(results, private.HookPostReceiveBranchResult{})
				continue
			}

			pr, err := issues_model.GetUnmergedPullRequest(ctx, repo.ID, baseRepo.ID, branch, baseRepo.DefaultBranch, issues_model.PullRequestFlowGithub)
			if err != nil && !errors.Is(err, util.ErrNotExist) {
				return nil, fmt.Errorf("failed to get active PR for branch %s: %v", branch, err)
			}
			if pr == nil {
				results = append(results, private.HookPostReceiveBranchResult{
					Message: setting.Git.PullRequestPushMessage && baseRepo.AllowsPulls(ctx),
					Create:  true,
					Branch:  branch,
					URL:     fmt.Sprintf("%s/pulls/new/%s", repo.HTMLURL(), util.PathEscapeSegments(branch)),
				})
			} else {
				results = append(results, private.HookPostReceiveBranchResult{
					Message: setting.Git.PullRequestPushMessage && baseRepo.AllowsPulls(ctx),
					Create:  false,
					Branch:  branch,
					URL:     fmt.Sprintf("%s/pulls/%d", baseRepo.HTMLURL(), pr.Index),
				})
			}
		}
	}
	return &private.HookPostReceiveResult{Results: results}, nil
}
