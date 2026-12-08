// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pullpush

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/private"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/automerge"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"
)

func Apply(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, perm access_model.Permission, doer *user_model.User, update *repo_module.PushUpdateOptions, opts private.PullRequestPushOptions) []string {
	if !opts.Create && opts.Target == "" && opts.Title == nil && opts.Description == nil && !opts.Draft && len(opts.Labels) == 0 && !opts.AutoMerge && !opts.RemoveSourceBranch {
		return nil
	}
	if !repo.AllowsPulls(ctx) {
		return []string{"Pull requests are disabled in this repository."}
	}
	if !perm.CanRead(unit.TypePullRequests) || !perm.CanWrite(unit.TypeCode) {
		return []string{"Permission denied to manage pull requests with this credential."}
	}
	head, target := update.RefName(), util.IfZero(opts.Target, repo.DefaultBranch)
	if head == target {
		return []string{"The source and target branch must differ."}
	}
	if !git.IsBranchExist(ctx, repo, target) {
		return []string{fmt.Sprintf("Target branch %q does not exist.", target)}
	}

	release, err := globallock.Lock(ctx, fmt.Sprintf("pull_push_%d:%s", repo.ID, head))
	if err != nil {
		return []string{optionFailure("look up pull request", err)}
	}
	defer release()

	commit, err := gitRepo.GetBranchCommit(ctx, head)
	if err != nil {
		return []string{optionFailure("read source branch", err)}
	}
	if commit.ID.String() != update.NewCommitID {
		return []string{"The source branch changed again before the pull request options could be applied."}
	}
	var messages []string
	if opts.Draft && len(setting.Repository.PullRequest.WorkInProgressPrefixes) == 0 {
		messages = append(messages, "merge_request.draft: no draft title prefix is configured")
		if opts.AutoMerge {
			messages = append(messages, "merge_request.auto_merge: draft pull requests cannot be merged")
		}
		opts.Draft, opts.AutoMerge = false, false
	}
	if opts.AutoMerge && update.IsUpdateRef() {
		if err := repo_service.SyncPushedPullRequests(ctx, repo, gitRepo, doer, update, commit); err != nil {
			messages = append(messages, optionFailure("synchronise pull request before auto-merge", err))
			opts.AutoMerge = false
		}
	}
	pr, err := issues_model.GetUnmergedPullRequest(ctx, repo.ID, repo.ID, head, target, issues_model.PullRequestFlowGithub)
	if err != nil && !issues_model.IsErrPullRequestNotExist(err) {
		return append(messages, optionFailure("look up pull request", err))
	}
	if pr == nil && !opts.Create {
		return append(messages, fmt.Sprintf("No open pull request targets %q. Use merge_request.create to open one.", target))
	}

	cfg := repo.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig()
	if pr == nil {
		pr, err = createPullRequest(ctx, repo, gitRepo, perm, doer, cfg, head, target, commit, opts)
		if err != nil {
			return append(messages, optionFailure("merge_request.create", err))
		}
		messages = append(messages, fmt.Sprintf("Created %s (target %q)", pr.Issue.HTMLURL(ctx), target))
		if opts.Title != nil {
			messages = append(messages, "merge_request.title applied")
		}
		if opts.Description != nil {
			messages = append(messages, "merge_request.description applied")
		}
		if opts.Draft {
			messages = append(messages, "merge_request.draft applied")
		}
	} else {
		if err := pr.LoadIssue(ctx); err != nil {
			return append(messages, optionFailure("load pull request", err))
		}
		pr.Issue.Repo = repo
		pr.BaseRepo, pr.HeadRepo = repo, repo
		messages = append(messages, "Using "+pr.Issue.HTMLURL(ctx))
		messages = append(messages, editPullRequest(ctx, perm, doer, pr.Issue, opts)...)
	}

	messages = append(messages, applyLabels(ctx, perm, doer, pr.Issue, opts.Labels)...)
	if opts.RemoveSourceBranch && !opts.AutoMerge {
		messages = append(messages, "merge_request.remove_source_branch requires auto-merge in the same push.")
	}
	if opts.AutoMerge {
		messages = append(messages, scheduleAutoMerge(ctx, gitRepo, perm, doer, pr, cfg, opts)...)
	}
	return messages
}

func createPullRequest(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, perm access_model.Permission, doer *user_model.User, cfg *repo_model.PullRequestsConfig, head, target string, commit *git.Commit, opts private.PullRequestPushOptions) (*issues_model.PullRequest, error) {
	targetID, err := gitRepo.GetBranchCommitID(ctx, target)
	if err != nil {
		return nil, err
	}
	mergeBase, err := git.MergeBase(ctx, repo, targetID, commit.ID.String())
	if errors.Is(err, util.ErrNotExist) {
		return nil, errUnrelatedBranches
	} else if err != nil {
		return nil, err
	}
	if mergeBase == commit.ID.String() {
		return nil, errNoChanges
	}
	issue := &issues_model.Issue{
		RepoID: repo.ID, Repo: repo, PosterID: doer.ID, Poster: doer, IsPull: true,
		Title: util.IfZero(strings.TrimSpace(commit.MessageTitle()), head), Content: commit.MessageBody(),
	}
	if opts.Title != nil {
		issue.Title = *opts.Title
	}
	if opts.Description != nil {
		issue.Content = *opts.Description
	}
	if opts.Draft {
		issue.Title = draftTitle(issue.Title)
	}
	pr := &issues_model.PullRequest{
		HeadRepoID: repo.ID, HeadRepo: repo, HeadBranch: head,
		BaseRepoID: repo.ID, BaseRepo: repo, BaseBranch: target,
		Type: issues_model.PullRequestGitea, Flow: issues_model.PullRequestFlowGithub,
		AllowMaintainerEdit: cfg.DefaultAllowMaintainerEdit,
	}
	if err := pull_service.NewPullRequest(ctx, perm, &pull_service.NewPullRequestOptions{Repo: repo, Issue: issue, PullRequest: pr}); err != nil {
		return nil, err
	}
	return pr, nil
}

func draftTitle(title string) string {
	if !issues_model.HasWorkInProgressPrefix(title) {
		return setting.Repository.PullRequest.WorkInProgressPrefixes[0] + " " + title
	}
	return title
}

func editPullRequest(ctx context.Context, perm access_model.Permission, doer *user_model.User, issue *issues_model.Issue, opts private.PullRequestPushOptions) (messages []string) {
	canEdit := issue.IsPoster(doer.ID) || perm.CanWrite(unit.TypePullRequests)
	if opts.Title != nil || opts.Draft {
		option := "merge_request.title"
		if opts.Draft {
			option = "merge_request.draft"
			if opts.Title != nil {
				option = "merge_request.title and merge_request.draft"
			}
		}
		title := issue.Title
		if opts.Title != nil {
			title = *opts.Title
		}
		if opts.Draft || issues_model.HasWorkInProgressPrefix(issue.Title) {
			title = draftTitle(title)
		}
		if !canEdit {
			messages = append(messages, option+": permission denied")
		} else {
			oldTitle := issue.Title
			if err := issue_service.ChangeTitle(ctx, issue, doer, title); err != nil {
				issue.Title = oldTitle
				messages = append(messages, optionFailure(option, err))
			} else {
				messages = append(messages, option+" applied")
			}
		}
	}
	if opts.Description != nil {
		if !canEdit {
			messages = append(messages, "merge_request.description: permission denied")
		} else if err := issue_service.ChangeContent(ctx, issue, doer, *opts.Description, issue.ContentVersion); err != nil {
			messages = append(messages, optionFailure("merge_request.description", err))
		} else {
			messages = append(messages, "merge_request.description applied")
		}
	}
	return messages
}

func applyLabels(ctx context.Context, perm access_model.Permission, doer *user_model.User, issue *issues_model.Issue, names []string) (messages []string) {
	if len(names) == 0 {
		return nil
	}
	if err := issue.Repo.LoadOwner(ctx); err != nil {
		return []string{optionFailure("merge_request.label", err)}
	}
	for _, name := range names {
		option := fmt.Sprintf("merge_request.label=%q", name)
		if !perm.CanWrite(unit.TypePullRequests) {
			messages = append(messages, option+": permission denied")
			continue
		}
		label, err := issues_model.GetLabelInRepoByName(ctx, issue.RepoID, name)
		if errors.Is(err, util.ErrNotExist) && issue.Repo.Owner.IsOrganization() {
			label, err = issues_model.GetLabelInOrgByName(ctx, issue.Repo.OwnerID, name)
		}
		if errors.Is(err, util.ErrNotExist) {
			messages = append(messages, fmt.Sprintf("merge_request.label: unknown label %q", name))
			continue
		}
		if errors.Is(err, util.ErrInvalidArgument) {
			messages = append(messages, fmt.Sprintf("merge_request.label: ambiguous label %q", name))
			continue
		}
		if err != nil {
			messages = append(messages, optionFailure(option, err))
			continue
		}
		if issues_model.HasIssueLabel(ctx, issue.ID, label.ID) {
			messages = append(messages, fmt.Sprintf("Label %q already applied", name))
		} else if err := issue_service.AddRemoveLabels(ctx, issue, doer, []*issues_model.Label{label}, nil); err != nil {
			messages = append(messages, optionFailure(option, err))
		} else {
			messages = append(messages, fmt.Sprintf("Added label %q", name))
		}
	}
	return messages
}

func scheduleAutoMerge(ctx context.Context, gitRepo *git.Repository, perm access_model.Permission, doer *user_model.User, pr *issues_model.PullRequest, cfg *repo_model.PullRequestsConfig, opts private.PullRequestPushOptions) (messages []string) {
	var removalMessage string
	if opts.RemoveSourceBranch {
		removalMessage = "merge_request.remove_source_branch: source branch removal could not be scheduled"
	}
	defer func() {
		if removalMessage != "" {
			messages = append(messages, removalMessage)
		}
	}()
	if opts.Draft {
		return []string{"merge_request.auto_merge: draft pull requests cannot be merged"}
	}
	style := cfg.DefaultMergeStyle
	if style == repo_model.MergeStyleManuallyMerged || !cfg.IsMergeStyleAllowed(style) {
		styles := []repo_model.MergeStyle{repo_model.MergeStyleMerge, repo_model.MergeStyleRebase, repo_model.MergeStyleRebaseMerge, repo_model.MergeStyleSquash, repo_model.MergeStyleFastForwardOnly}
		index := slices.IndexFunc(styles, cfg.IsMergeStyleAllowed)
		if index == -1 {
			return []string{"merge_request.auto_merge: no automatic merge style is enabled"}
		}
		style = styles[index]
	}
	if err := pull_service.CheckPullMergeable(ctx, doer, &perm, pr, pull_service.MergeCheckTypeAuto, style, false); err != nil {
		return []string{optionFailure("merge_request.auto_merge", err)}
	}
	message, body, err := pull_service.GetDefaultMergeMessage(ctx, gitRepo, pr, style)
	if err != nil {
		return []string{optionFailure("merge_request.auto_merge", err)}
	}
	if style == repo_model.MergeStyleSquash {
		commits, err := pull_service.GetSquashMergeCommitMessages(ctx, pr)
		if err != nil {
			return []string{optionFailure("merge_request.auto_merge", err)}
		}
		body = git.CommitMessageMerge(commits, body)
	}
	if body = strings.TrimSpace(body); body != "" {
		message += "\n\n" + body
	}

	var remove *bool
	if opts.RemoveSourceBranch {
		if err := repo_service.CanDeleteBranchWithPermission(ctx, pr.HeadRepo, pr.HeadBranch, doer, perm); err != nil {
			removalMessage = optionFailure("merge_request.remove_source_branch", err)
			remove = new(false)
		} else if rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, pr.BaseRepoID, pr.BaseBranch); err != nil {
			removalMessage = optionFailure("merge_request.remove_source_branch", err)
		} else if rule != nil && rule.RequireMergeQueue {
			removalMessage = "merge_request.remove_source_branch: the merge queue uses the repository's branch deletion setting"
		} else {
			remove = new(true)
		}
	}
	deleteBranch, err := pull_service.ShouldDeleteBranchAfterMerge(ctx, remove, pr.BaseRepo, pr)
	if err != nil {
		return append(messages, optionFailure("merge_request.auto_merge", err))
	}
	if err := automerge.ScheduleAutoMerge(ctx, doer, pr, style, message, deleteBranch); pull_model.IsErrAlreadyScheduledToAutoMerge(err) {
		messages = append(messages, "auto-merge already scheduled")
		if opts.RemoveSourceBranch && remove != nil && *remove {
			exists, scheduled, err := pull_model.GetScheduledMergeByPullID(ctx, pr.ID)
			if err == nil && exists && scheduled.DeleteBranchAfterMerge {
				removalMessage = "Source branch removal already requested after merge"
			} else {
				removalMessage = "merge_request.remove_source_branch: existing auto-merge settings were not changed"
			}
		}
	} else if err != nil {
		messages = append(messages, optionFailure("merge_request.auto_merge", err))
	} else {
		messages = append(messages, "auto-merge scheduled")
		if remove != nil && *remove {
			removalMessage = "Source branch removal requested after merge"
		}
	}
	return messages
}

var (
	errUnrelatedBranches = errors.New("the branches have no common history")
	errNoChanges         = errors.New("the source branch has no new commits")
)

func optionFailure(option string, err error) string {
	switch {
	case errors.Is(err, util.ErrPermissionDenied), errors.Is(err, pull_service.ErrNoPermissionToMerge), errors.Is(err, git_model.ErrBranchIsProtected):
		return option + ": permission denied"
	case errors.Is(err, pull_service.ErrIsWorkInProgress), errors.Is(err, pull_service.ErrNotMergeableState),
		errors.Is(err, pull_service.ErrHeadCommitsNotAllVerified), errors.Is(err, pull_service.ErrDependenciesLeft),
		errors.Is(err, pull_service.ErrHasMerged), errors.Is(err, pull_service.ErrIsClosed),
		errors.Is(err, errUnrelatedBranches), errors.Is(err, errNoChanges):
		return option + ": " + err.Error()
	default:
		log.Error("Pull request push option %s: %v", option, err)
		return option + ": could not apply option"
	}
}
