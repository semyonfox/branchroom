// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/url"
	"slices"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/htmlutil"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/forms"
	git_service "gitea.dev/services/git"
	"gitea.dev/services/githubsync"
	pull_service "gitea.dev/services/pull"
)

var gitHubMergeStyles = []repo_model.MergeStyle{repo_model.MergeStyleMerge, repo_model.MergeStyleSquash, repo_model.MergeStyleRebase}

// mergeOnGitHub takes over the merge request when people work through GitHub, and reports whether it did
func mergeOnGitHub(ctx *context.Context, issue *issues_model.Issue, form *forms.MergePullRequestForm) bool {
	mode, err := repo_model.GetGitHubSyncMode(ctx, issue.RepoID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	if mode != repo_model.GitHubSyncWork {
		return false
	}
	if form.ForceMerge || form.MergeWhenChecksSucceed || (form.DeleteBranchAfterMerge != nil && *form.DeleteBranchAfterMerge) {
		ctx.JSONError(ctx.Tr("repo.pulls.github_merge.option"))
		return true
	}
	merge, err := githubsync.RequestMerge(ctx, ctx.Doer, ctx.Repo.Permission, issue.PullRequest, githubsync.MergeOptions{
		Method: repo_model.MergeStyle(form.Do), HeadSHA: form.HeadCommitID, Title: form.MergeTitleField, Message: form.MergeMessageField, Below: form.MergeBelow,
	})
	switch {
	case errors.Is(err, pull_service.ErrNoPermissionToMerge):
		ctx.JSONError(ctx.Tr("repo.pulls.no_merge_access"))
		return true
	case err != nil:
		ctx.JSONErrorAuto(err)
		return true
	case !merge.Waiting():
		ctx.JSONError(ctx.Tr("repo.pulls.github_merge.failed", merge.Message))
		return true
	}
	to := queueRedirect(ctx, issue.Link())
	if u, err := url.Parse(to); err == nil && u.Query().Has("did") {
		query := u.Query()
		query.Set("did", "github_merge") // it is asked for, not merged
		u.RawQuery = query.Encode()
		to = u.String()
	}
	ctx.JSONRedirect(to)
	return true
}

func gitHubAccountLink() string { return setting.AppSubURL + "/user/settings/github" }

// prepareGitHubMergeBox replaces the local merge with a request to GitHub, and reports whether GitHub is in charge
func (prInfo *pullRequestViewInfo) prepareGitHubMergeBox(ctx *context.Context, prConfig repo_model.PullRequestsConfig) bool {
	pull, data := prInfo.issue.PullRequest, prInfo.MergeBoxData
	s, err := repo_model.GetGitHubSync(ctx, pull.BaseRepoID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	if s == nil || !s.Mode.OwnsMerges() {
		return false
	}
	tr := ctx.Locale.Tr
	data.MergeQueueLink, data.UpdatePrimaryAction, data.UpdateStyleOptions = "", nil, nil
	data.ShowMergeInstructions, data.canBypassProtection, data.mergeSigningError = false, false, nil
	defer func() {
		if !ctx.Written() && data.MergeSection == nil {
			prInfo.prepareMergeBoxSections(ctx)
		}
	}()

	var remote template.HTML
	if item, err := repo_model.GetGitHubSyncItemByLocal(ctx, pull.BaseRepoID, repo_model.GitHubItemIssue, pull.IssueID); err != nil {
		ctx.ServerErrorAuto(err)
		return true
	} else if item != nil && item.RemoteID != 0 {
		remote = htmlutil.HTMLFormat(`<a href="%s">%s#%d</a>`, fmt.Sprintf("%s%s/pull/%d", githubsync.GitBaseURL, s.FullName(), item.RemoteID), s.FullName(), item.RemoteID)
	}
	if remote == "" {
		data.mergeBlockers = append(data.mergeBlockers, tr("repo.pulls.github_merge.not_on_github"))
		return true
	}
	if s.Mode != repo_model.GitHubSyncWork {
		data.mergeBlockers = append(data.mergeBlockers, tr("repo.pulls.github_merge.there", remote))
		return true
	}

	merge, err := repo_model.GetGitHubMerge(ctx, pull.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	if merge.Waiting() {
		data.ReloadingInterval = 5000
		data.mergeBlockers = nil
		prInfo.prepareMergeBoxSections(ctx)
		data.MergeSection = &pullMergeBoxSection{StatusIconClass: "ring-spinner", SectionTitle: tr("repo.pulls.github_merge.asked"), SectionDetails: []template.HTML{tr("repo.pulls.github_merge.asked_desc", remote)}}
		if merge.State == repo_model.GitHubMergeEnqueued {
			data.MergeSection.SectionTitle = tr("repo.pulls.github_merge.enqueued")
		}
		return true
	}
	readiness, err := pull_service.GetReadiness(ctx, pull)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	known, err := repo_model.GetGitHubPull(ctx, pull.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	if known != nil && known.Draft && prInfo.workInProgressPrefix == "" {
		data.mergeBlockers = append(data.mergeBlockers, tr("repo.pulls.github_merge.draft", remote))
	}
	if merge != nil {
		data.mergeBlockers = append(data.mergeBlockers, tr("repo.pulls.github_merge.failed", merge.Message))
	}
	if slices.Contains(readiness.Blockers, pull_service.BlockerGitHubNotReady) {
		data.mergeBlockers = append(data.mergeBlockers, tr("repo.pulls.github_merge.state_"+known.MergeableState, remote))
		data.ReloadingInterval = 15000 // an approval here only counts once GitHub has it
	}
	if !data.hasPermToMerge {
		return true
	}
	if account, err := repo_model.GetGitHubAccount(ctx, ctx.Doer.ID); err != nil {
		ctx.ServerErrorAuto(err)
		return true
	} else if account == nil {
		data.mergeBlockers = append(data.mergeBlockers, tr("repo.pulls.github_merge.link_account", gitHubAccountLink()))
		return true
	} else if account.Rejected {
		data.mergeBlockers = append(data.mergeBlockers, tr("repo.github_note.rejected", gitHubAccountLink()))
		return true
	}
	below, err := githubsync.BelowInStack(ctx, pull)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}

	prConfig.AllowRebaseMerge, prConfig.AllowFastForwardOnly, prConfig.AllowManualMerge, prConfig.DefaultDeleteBranchAfterMerge = false, false, false, false
	prInfo.prepareMergeBoxFormProps(ctx, &prConfig, ctx.Repo.GitRepo)
	if ctx.Written() || data.MergeFormProps == nil {
		return true
	}
	onlyGitHubLeft := !slices.ContainsFunc(readiness.Blockers, func(b pull_service.ReadinessBlocker) bool { return b != pull_service.BlockerGitHubNotReady })
	data.IsMergeStateClean = data.IsMergeStateClean && len(readiness.Blockers) == 0
	delete(data.MergeFormProps, "branchCleanup")
	styles, _ := data.MergeFormProps["mergeStyles"].([]*pullMergeStyleProps)
	for _, style := range styles {
		style.TextDoMerge = tr("repo.pulls.github_merge.ask_" + string(style.Name))
		style.TextConfirmMerge = style.TextDoMerge
	}
	props := map[string]any{"canMergeNow": onlyGitHubLeft, "showAutoMerge": false, "canBypassMerge": false, "isMergeStateClean": data.IsMergeStateClean, "textCmdMergeHint": tr("repo.pulls.github_merge.hint")}
	if len(below) > 0 {
		props["textMergeBelow"] = tr("repo.pulls.github_merge.also", githubsync.PullNumbers(below))
	}
	maps.Copy(data.MergeFormProps, props)
	if readiness.ChecksState.IsPending() {
		data.ReloadingInterval = 5000
	}
	return true
}

// prepareGitHubNote says before somebody writes a comment whether GitHub will get it, and what did not get there
func prepareGitHubNote(ctx *context.Context, issue *issues_model.Issue) {
	if !ctx.IsSigned {
		return
	}
	s, err := repo_model.GetGitHubSync(ctx, issue.RepoID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if !s.Connected() {
		return
	}
	ctx.Data["GitHubUnsent"] = githubsync.Unsent(s, issue.Index)
	switch {
	case !s.Mode.WritesDiscussions():
		ctx.Data["GitHubNote"] = ctx.Tr("repo.github_note.stays")
	case s.Mode == repo_model.GitHubSyncWork:
		account, err := repo_model.GetGitHubAccount(ctx, ctx.Doer.ID)
		if err != nil {
			ctx.ServerErrorAuto(err)
		} else if account == nil {
			ctx.Data["GitHubNote"] = ctx.Tr("repo.github_note.account", gitHubAccountLink())
		} else if account.Rejected {
			ctx.Data["GitHubNote"] = ctx.Tr("repo.github_note.rejected", gitHubAccountLink())
		}
	}
}

// newIssueOnGitHub sends a person to the place where issues are opened while GitHub is in charge of them, and reports whether it did
func newIssueOnGitHub(ctx *context.Context) bool {
	s, err := repo_model.GetGitHubSync(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	if s == nil || !s.Mode.OwnsMerges() {
		return false
	}
	ctx.Redirect(githubsync.GitBaseURL + s.FullName() + "/issues/new")
	return true
}

// prepareNewPullOnGitHub offers GitHub's form for a new pull request where the one here would be refused
func prepareNewPullOnGitHub(ctx *context.Context, ci *git_service.CompareInfo) {
	s, err := repo_model.GetGitHubSync(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if s == nil || !s.Mode.OwnsMerges() {
		return
	}
	link := githubsync.GitBaseURL + s.FullName() + "/compare"
	if ci.IsSameRepository() {
		link += "/" + util.PathEscapeSegments(ci.BaseRef.ShortName()) + "..." + util.PathEscapeSegments(ci.HeadRef.ShortName()) + "?expand=1"
	}
	ctx.Data["OpenOnGitHub"] = link
}

// adaptQueueToGitHub keeps the inbox to what GitHub would accept
func adaptQueueToGitHub(ctx *context.Context, issue *issues_model.Issue, bar *inboxQueueBar) {
	mode, err := repo_model.GetGitHubSyncMode(ctx, issue.RepoID)
	if err != nil || !mode.OwnsMerges() {
		return
	}
	tr := ctx.Locale.TrString
	off := func(label, why string) {
		bar.Fix, bar.Why, bar.ApproveFirst = queueFix{Kind: "off", Label: tr(label)}, tr(why), false
	}
	linked := true
	if mode == repo_model.GitHubSyncWork {
		_, err := repo_model.GetUsableGitHubAccount(ctx, ctx.Doer.ID)
		linked = err == nil
		if !linked && bar.CanReview {
			bar.CanReview, bar.ReviewReason = false, tr("inbox.queue_why_github_account")
		}
	}
	switch bar.Fix.Kind {
	case "merge":
		switch {
		case !linked:
			bar.Why = tr("inbox.queue_why_github_account")
			bar.Fix, bar.ApproveFirst = queueFix{Kind: "link", Label: tr("inbox.queue_fix_github_account"), URL: gitHubAccountLink()}, false
		case bar.ApproveFirst:
			off("inbox.queue_off_approvals_missing", "inbox.queue_why_github_approve")
		default:
			if !slices.Contains(gitHubMergeStyles, bar.MergeStyle) {
				off("inbox.queue_off_unknown", "repo.pulls.github_merge.method")
				return
			}
			bar.OnGitHub, bar.Fix.Label = true, tr("inbox.queue_github_merge")
		}
	case "automerge":
		off("inbox.queue_off_checks_pending", "inbox.queue_why_checks_pending")
	case "update":
		off("inbox.queue_off_branch_outdated", "inbox.queue_why_branch_outdated")
	case "ready":
		if issue.PullRequest.GetWorkInProgressPrefix(ctx) == "" {
			off("inbox.queue_off_draft", "inbox.queue_why_github_draft")
		}
	}
}

func prepareSendStack(ctx *context.Context, issue *issues_model.Issue, stack pull_service.Stack) {
	if !ctx.IsSigned || stack.Partial || len(stack.Layers) < 2 {
		return
	}
	mode, err := repo_model.GetGitHubSyncMode(ctx, issue.RepoID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["CanSendStack"] = mode == repo_model.GitHubSyncWork
}

func SendPullStackToGitHub(ctx *context.Context) {
	issue := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if !issue.IsPull {
		ctx.NotFound()
		return
	}
	sent, err := githubsync.SendStack(ctx, ctx.Doer, ctx.Repo.Repository, issue.PullRequest)
	if err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	if sent {
		ctx.Flash.Success(ctx.Tr("repo.pulls.stack.github.sent"))
	} else {
		ctx.Flash.Info(ctx.Tr("repo.pulls.stack.github.known"))
	}
	ctx.JSONRedirect(issue.Link() + "/stack")
}
