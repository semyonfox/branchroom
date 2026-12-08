// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"errors"
	"fmt"
	"net/http"

	audit_model "gitea.dev/models/audit"
	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/private"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/reqctx"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	"gitea.dev/services/audit"
	gitea_context "gitea.dev/services/context"
	pull_service "gitea.dev/services/pull"
	"gitea.dev/services/pullpush"
	repo_service "gitea.dev/services/repository"
)

func hookPostReceiveCollectPushUpdates(opts *private.HookOptions, repo *repo_model.Repository) []*repo_module.PushUpdateOptions {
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
				RepoUserName:    repo.OwnerName,
				RepoName:        repo.Name,
			}
			updates = append(updates, option)
		}
	}
	return updates
}

func hookPostReceiveSyncDatabaseBranches(ctx *gitea_context.PrivateContext, opts *private.HookOptions, repo *repo_model.Repository, updates []*repo_module.PushUpdateOptions) {
	branchNames := make([]string, 0, len(updates))
	for _, update := range updates {
		if !update.RefFullName.IsBranch() {
			continue
		}
		branchNames = append(branchNames, update.RefFullName.BranchName())
		if !update.IsDelRef() {
			pull_service.UpdatePullsRefs(ctx, ctx.Doer, repo, update.RefFullName.BranchName(), opts.PullRequestID)
		}
	}

	if len(branchNames) == 0 {
		return
	}

	gitRepo, err := git.RepositoryFromRequestContextOrOpen(ctx, repo)
	if err != nil {
		log.Error("failed to open git repo: %v", err)
		return
	}

	if err = repo_service.SyncBranchesToDB(ctx, repo, opts.UserID, gitRepo, branchNames); err != nil {
		log.Error("failed to sync branch to DB: %v", err)
	}
}

// HookPostReceive updates services and users
func HookPostReceive(ctx *gitea_context.PrivateContext) {
	opts := web.GetForm[*private.HookOptions](ctx)
	if opts.IsWiki {
		setting.PanicInDevOrTesting("wiki hook-post-receive is not supported")
		return
	}
	if !loadContextDoerPermission(ctx, opts.UserID, opts.UserExtDoerData) {
		return
	}

	// In the post-receive hook, the git repo has received all changes,
	// So even if any error happens, nothing can be stopped or undone, so the errors should be skipped
	repo := ctx.Repo.Repository
	wasEmpty := repo.IsEmpty
	updates := hookPostReceiveCollectPushUpdates(opts, repo)
	pusher, err := user_model.GetDoerPermissionUser(ctx, opts.UserID, opts.UserExtDoerData)
	if err != nil {
		log.Error("load pusher %d for the audit log: %v", opts.UserID, err)
	}
	// this request comes from the server's own hook, the client address is on the repository:git:write event
	if store := reqctx.GetRequestDataStore(ctx); store != nil {
		audit.SetRequestInfo(store, audit_model.OriginGit, "")
	}
	for i, ref := range opts.RefFullNames {
		if err := branchroom_model.RecordPushReceipt(ctx, opts.UserExtDoerData, repo.ID, string(ref), opts.OldCommitIDs[i], opts.NewCommitIDs[i]); err != nil {
			log.Error("record agent push receipt: %v", err)
		}
		if pusher != nil {
			audit.RecordAs(ctx, pusher, audit_model.RepositoryGitPush, repo,
				"ref", string(ref), "old_commit", opts.OldCommitIDs[i], "new_commit", opts.NewCommitIDs[i])
		}
	}

	hookPostReceiveUpdateRepoByOptions(ctx, opts, repo) // push options are only honored while the repo is still empty
	hookPostReceiveSyncDatabaseBranches(ctx, opts, repo, updates)

	if len(opts.PullRequestPushOptions) > 0 {
		results := hookPostReceivePullRequestOptions(ctx, opts.PullRequestPushOptions, updates)
		ctx.JSON(http.StatusOK, private.HookPostReceiveResult{Results: results})
		return
	}
	hookPostReceiveQueueUpdates(updates...)

	if wasEmpty && !repo.IsFork {
		ctx.JSON(http.StatusOK, private.HookPostReceiveResult{})
		return
	}
	hookPostReceiveRespondWithTrailer(ctx, opts, repo)
}

func hookPostReceiveQueueUpdates(updates ...*repo_module.PushUpdateOptions) {
	if err := repo_service.PushUpdates(updates...); err != nil {
		log.Error("failed to push updates: %v", err)
	}
}

// same limit as GitLab, so a push of many branches can't open a PR for each inside the hook
const maxPullRequestOptionBranches = 10

func hookPostReceivePullRequestOptions(ctx *gitea_context.PrivateContext, lines []string, updates []*repo_module.PushUpdateOptions) []private.HookPostReceiveBranchResult {
	opts, warnings := private.ParsePullRequestPushOptions(lines)
	var results []private.HookPostReceiveBranchResult
	if len(warnings) > 0 {
		results = append(results, private.HookPostReceiveBranchResult{PushOptionMessages: warnings})
	}
	if !opts.Create && opts.Target == "" && opts.Title == nil && opts.Description == nil && !opts.Draft && len(opts.Labels) == 0 && !opts.AutoMerge && !opts.RemoveSourceBranch {
		hookPostReceiveQueueUpdates(updates...)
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
	hookPostReceiveQueueUpdates(otherRefs...)
	if len(branches) > maxPullRequestOptionBranches {
		hookPostReceiveQueueUpdates(branches...)
		return append(results, private.HookPostReceiveBranchResult{PushOptionMessages: []string{
			fmt.Sprintf("Pull request options were ignored: they apply to at most %d branches per push.", maxPullRequestOptionBranches),
		}})
	}
	for _, update := range branches {
		if messages := hookPostReceiveApplyPullRequestOptions(ctx, update, opts); len(messages) > 0 {
			results = append(results, private.HookPostReceiveBranchResult{Branch: update.RefName(), PushOptionMessages: messages})
		}
	}
	if len(results) == 0 {
		results = append(results, private.HookPostReceiveBranchResult{PushOptionMessages: []string{"Pull request options require a branch update."}})
	}
	return results
}

func hookPostReceiveApplyPullRequestOptions(ctx *gitea_context.PrivateContext, update *repo_module.PushUpdateOptions, opts private.PullRequestPushOptions) (messages []string) {
	defer hookPostReceiveQueueUpdates(update)
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Error("apply pull request push options to %s:%s: %v\n%s", update.RepoFullName(), update.RefName(), recovered, log.Stack(2))
			messages = []string{"Could not apply pull request options."}
		}
	}()
	return pullpush.Apply(ctx, ctx.Repo.Repository, ctx.Repo.GitRepo, ctx.Repo.Permission, ctx.Doer, update, opts)
}

func hookPostReceiveUpdateRepoByOptions(ctx *gitea_context.PrivateContext, opts *private.HookOptions, repo *repo_model.Repository) {
	isPrivate := opts.GitPushOptions.Bool(private.GitPushOptionRepoPrivate)
	isTemplate := opts.GitPushOptions.Bool(private.GitPushOptionRepoTemplate)
	// Handle Push Options
	if !isPrivate.Has() && !isTemplate.Has() {
		return
	}

	if !ctx.Repo.Permission.IsAdmin() {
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
		(isPrivate.Value() || !setting.Repository.ForcePrivate || ctx.Doer.IsAdmin) {
		repo.IsPrivate = isPrivate.Value()
		if err := repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "is_private"); err != nil {
			log.Error("failed to update repo is_private: %v", err)
		} else {
			audit.RecordAs(ctx, ctx.Doer, audit_model.RepositoryVisibility, repo, "visibility", repo.IsPrivate)
		}
	}
	if isTemplate.Has() && repo.IsTemplate != isTemplate.Value() {
		repo.IsTemplate = isTemplate.Value()
		if err := repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "is_template"); err != nil {
			log.Error("failed to update repo is_template: %v", err)
		}
	}
}

func hookPostReceiveRespondWithTrailer(ctx *gitea_context.PrivateContext, opts *private.HookOptions, repo *repo_model.Repository) {
	results := make([]private.HookPostReceiveBranchResult, 0, len(opts.OldCommitIDs))
	baseRepo := repo
	if repo.IsFork {
		if err := repo.GetBaseRepo(ctx); err != nil {
			ctx.PrivateInternalErrorf("failed to load base repo: %v", err)
			return
		}
		if repo.BaseRepo.AllowsPulls(ctx) {
			baseRepo = repo.BaseRepo
		}
	}

	if !baseRepo.AllowsPulls(ctx) {
		// We can stop there's no need to go any further
		ctx.JSON(http.StatusOK, private.HookPostReceiveResult{})
		return
	}

	// Now handle the pull request notification trailers
	for i := range opts.OldCommitIDs {
		refFullName := opts.RefFullNames[i]
		newCommitID := opts.NewCommitIDs[i]

		// If we've pushed a branch (and not deleted it)
		if !git.IsEmptyCommitID(newCommitID) && refFullName.IsBranch() {
			branch := refFullName.BranchName()

			if branch == baseRepo.DefaultBranch && !repo.IsFork {
				// If our branch is the default branch of an unforked repo - there's no PR to create or refer to
				results = append(results, private.HookPostReceiveBranchResult{})
				continue
			}

			pr, err := issues_model.GetUnmergedPullRequest(ctx, repo.ID, baseRepo.ID, branch, baseRepo.DefaultBranch, issues_model.PullRequestFlowGithub)
			if err != nil && !errors.Is(err, util.ErrNotExist) {
				ctx.PrivateInternalErrorf("failed to get active PR for branch %s: %v", branch, err)
				return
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
	ctx.JSON(http.StatusOK, private.HookPostReceiveResult{Results: results})
}
