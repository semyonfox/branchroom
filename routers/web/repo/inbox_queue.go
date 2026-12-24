// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	inbox_service "gitea.dev/services/inbox"
	pull_service "gitea.dev/services/pull"
)

type inboxQueueBar struct {
	View     string
	Position int
	Count    int
	Next     string
	SkipURL  string
	ExitURL  string

	Done     *issues_model.Issue
	DoneDid  string
	DoneIcon string

	// every slot always renders, an unusable one says why in its place
	HeadSHA           string
	CanReview         bool
	ReviewReason      string
	Why               string
	Fix               queueFix
	ApproveFirst      bool // the doer's approval is part of the fix, so it is given first
	MergeStyle        repo_model.MergeStyle
	MergeLabel        string
	DeleteBranch      bool
	DeleteConsequence string
	OnGitHub          bool // GitHub is asked to merge
}

type queueFix struct {
	Kind  string
	Label string
	URL   string
	Data  map[string]string
}

// approvalBlockers clear once the doer approves
var approvalBlockers = []pull_service.ReadinessBlocker{pull_service.BlockerApprovals, pull_service.BlockerReviewRequests}

var mergeStyleLabels = map[repo_model.MergeStyle]string{
	repo_model.MergeStyleMerge:           "repo.pulls.merge_pull_request",
	repo_model.MergeStyleSquash:          "repo.pulls.squash_merge_pull_request",
	repo_model.MergeStyleRebase:          "repo.pulls.rebase_merge_pull_request",
	repo_model.MergeStyleRebaseMerge:     "repo.pulls.rebase_merge_commit_pull_request",
	repo_model.MergeStyleFastForwardOnly: "repo.pulls.fast_forward_only_merge_pull_request",
}

func prepareInboxQueue(ctx *context.Context, issue *issues_model.Issue) {
	view, skipped := inbox_service.ParseQueueCookie(ctx.GetSiteCookie(inbox_service.QueueCookie))
	if view == "" || !ctx.IsSigned {
		return
	}
	items, found, err := inbox_service.Queue(ctx, ctx.Locale, ctx.Doer, view)
	if err != nil || !found {
		return // the bar is a convenience, never a reason to fail the page
	}
	items = inbox_service.QueueOrder(items, skipped)
	next := fmt.Sprintf("%s/inbox/next?view=%s&from=%d", setting.AppSubURL, url.QueryEscape(view), issue.ID)
	bar := &inboxQueueBar{View: view, Count: len(items), Next: next, SkipURL: next + "&skip=1", ExitURL: setting.AppSubURL + "/inbox/next?exit=1&view=" + url.QueryEscape(view)}
	bar.Position = slices.IndexFunc(items, func(item api.InboxItem) bool { return item.ID == issue.ID }) + 1
	bar.Done, bar.DoneDid = queueReceipt(ctx)
	bar.DoneIcon = receiptIcons[bar.DoneDid]
	switch {
	case !issue.IsPull || issue.PullRequest == nil:
		bar.ReviewReason = ctx.Locale.TrString("inbox.queue_off_issue")
		bar.Fix = queueFix{Kind: "off", Label: bar.ReviewReason}
	case issue.PullRequest.HasMerged:
		bar.ReviewReason = ctx.Locale.TrString("inbox.queue_off_merged")
		bar.Fix = queueFix{Kind: "off", Label: bar.ReviewReason}
	case issue.IsClosed:
		bar.ReviewReason = ctx.Locale.TrString("inbox.queue_off_closed")
		bar.Fix = queueFix{Kind: "off", Label: bar.ReviewReason}
	default:
		prepareQueueDecision(ctx, issue, bar)
		adaptQueueToGitHub(ctx, issue, bar)
		if (bar.Fix.Kind == "merge" || bar.Fix.Kind == "automerge") && !bar.OnGitHub {
			cleanup, err := mergeBranchCleanup(ctx, issue, bar.DeleteBranch)
			if err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			if cleanup.Consequence != "" {
				bar.DeleteBranch = cleanup.Checked
				bar.DeleteConsequence = cleanup.Consequence
			}
		}
	}
	ctx.Data["InboxQueue"] = bar
}

var receiptIcons = map[string]string{
	"merged": "octicon-git-merge", "approve": "octicon-check", "reject": "octicon-file-diff", "comment": "octicon-comment",
	"scheduled": "octicon-clock", "updated": "octicon-sync", "ready": "octicon-check", "rerequested": "octicon-comment", "asked": "octicon-comment",
	"github_merge": "octicon-clock",
}

// queueReceipt names the item the last step acted on, if the viewer may still see it
func queueReceipt(ctx *context.Context) (*issues_model.Issue, string) {
	id, did := ctx.FormInt64("done"), ctx.FormString("did")
	if id <= 0 || !slices.Contains([]string{"merged", "approve", "reject", "comment", "scheduled", "updated", "ready", "rerequested", "asked", "github_merge"}, did) {
		return nil, ""
	}
	issue, err := issues_model.GetIssueByID(ctx, id)
	if err != nil || issue.LoadRepo(ctx) != nil {
		return nil, ""
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, ctx.Doer)
	if err != nil || !perm.CanReadIssuesOrPulls(issue.IsPull) {
		return nil, ""
	}
	return issue, did
}

// waitingOnChecks clear by themselves, so merging when they pass is a real fix
var waitingOnChecks = []pull_service.ReadinessBlocker{pull_service.BlockerChecksPending, pull_service.BlockerChecking}

func prepareQueueDecision(ctx *context.Context, issue *issues_model.Issue, bar *inboxQueueBar) {
	pr := issue.PullRequest
	tr := ctx.Locale.TrString
	bar.ReviewReason = tr("inbox.queue_off_yours")
	bar.Fix = queueFix{Kind: "off", Label: tr("inbox.queue_off_unknown")}
	r, err := pull_service.GetReadiness(ctx, pr)
	if err != nil {
		return // a pull request whose head is gone can still be skipped
	}
	line, err := pull_service.GetStatusLine(ctx, ctx.Doer, pr, r)
	if err != nil {
		log.Error("GetStatusLine: %v", err)
		return
	}
	bar.Why = line.Text(ctx.Locale)
	bar.HeadSHA = r.HeadSHA
	isAuthor := issue.IsPoster(ctx.Doer.ID)
	bar.CanReview = !isAuthor && ctx.Repo.Permission.CanRead(unit.TypePullRequests)
	if bar.CanReview {
		bar.ReviewReason = ""
	}
	if prUnit, err := issue.Repo.GetUnit(ctx, unit.TypePullRequests); err == nil {
		cfg := prUnit.PullRequestsConfig()
		bar.MergeStyle = cfg.DefaultMergeStyle
		bar.DeleteBranch = cfg.DefaultDeleteBranchAfterMerge
	}
	bar.MergeLabel = tr(mergeStyleLabels[bar.MergeStyle])
	canMerge, err := pull_service.IsUserAllowedToMerge(ctx, pr, ctx.Repo.Permission, ctx.Doer)
	if err != nil {
		return
	}

	rest := r.Blockers
	if bar.CanReview { // their approval is theirs to give, so it never counts against them
		rest = slices.DeleteFunc(slices.Clone(rest), func(b pull_service.ReadinessBlocker) bool { return slices.Contains(approvalBlockers, b) })
	}
	approveFirst := len(rest) != len(r.Blockers)
	onlyChecks := len(rest) > 0 && !slices.ContainsFunc(rest, func(b pull_service.ReadinessBlocker) bool { return !slices.Contains(waitingOnChecks, b) })
	switch {
	case len(rest) == 0 && canMerge:
		bar.ApproveFirst = approveFirst
		bar.Fix = queueFix{Kind: "merge", Label: tr(util.Iif(approveFirst, "inbox.queue_approve_merge", "inbox.queue_merge"))}
		return
	case len(rest) == 0:
		bar.Fix = queueFix{Kind: "off", Label: tr("inbox.queue_off_permission")}
		return
	case onlyChecks && canMerge:
		if r.Scheduled {
			bar.Fix = queueFix{Kind: "off", Label: tr("inbox.queue_off_scheduled")}
			return
		}
		bar.ApproveFirst = approveFirst
		bar.Fix = queueFix{Kind: "automerge", Label: tr(util.Iif(approveFirst, "inbox.queue_fix_approve_automerge", "inbox.queue_fix_automerge"))}
		return
	}

	top := rest[0]
	for _, b := range pull_service.BlockerOrder {
		if slices.Contains(rest, b) {
			top = b
			break
		}
	}
	bar.Fix = queueFix{Kind: "off", Label: tr("inbox.queue_off_" + string(top))}
	if err := issue.LoadPoster(ctx); err != nil {
		return
	}
	author := issue.Poster.Name
	switch top {
	case pull_service.BlockerChangesRequested:
		prepareChangesRequested(ctx, issue, r.HeadSHA, isAuthor, bar)
	case pull_service.BlockerConflict:
		if !pr.IsFilesConflicted() { // nothing to merge, or it couldn't be checked, so there is no conflict to fix
			bar.Fix.Label = tr("inbox.queue_off_unknown")
			return
		}
		if isAuthor {
			bar.Fix = queueFix{Kind: "link", Label: tr("inbox.queue_fix_how"), URL: issue.Link() + "#pull-conflict-help"}
			return
		}
		files := pr.ConflictedFiles
		if len(files) > 2 {
			files = append(slices.Clone(files[:2]), tr("inbox.queue_and_more"))
		}
		named := util.IfZero(strings.Join(files, ", "), tr("inbox.queue_some_files"))
		bar.Fix = queueFix{Kind: "ask", Label: tr("inbox.queue_fix_ask", author), URL: fmt.Sprintf("%s/issues/%d/comments", issue.Repo.Link(), issue.Index), Data: map[string]string{
			"content": tr("inbox.queue_ask_conflict", author, named, pr.BaseBranch, pr.BaseBranch),
		}}
	case pull_service.BlockerDraft:
		if isAuthor || ctx.Repo.Permission.CanWriteIssuesOrPulls(true) {
			prefix := pr.GetWorkInProgressPrefix(ctx)
			bar.Fix = queueFix{Kind: "ready", Label: tr("inbox.queue_fix_ready"), URL: fmt.Sprintf("%s/issues/%d/title", issue.Repo.Link(), issue.Index), Data: map[string]string{
				"title": strings.TrimSpace(issue.Title[len(prefix):]),
			}}
		}
	case pull_service.BlockerChecksFailing:
		if line.LogURL != "" {
			bar.Fix = queueFix{Kind: "link", Label: tr("inbox.queue_fix_failing"), URL: line.LogURL}
		}
	case pull_service.BlockerPrivatePublish:
		bar.Fix = queueFix{Kind: "link", Label: tr("repo.private.publish"), URL: fmt.Sprintf("%s/-/publish/%d", issue.Repo.Link(), issue.Index)}
	case pull_service.BlockerOutdated:
		if err := pr.LoadHeadRepo(ctx); err != nil {
			return
		}
		styles, err := pull_service.CheckUserAllowedToUpdate(ctx, pr, ctx.Doer, ctx.Repo.Permission)
		if err != nil || !(styles.MergeAllowed || styles.RebaseAllowed) {
			return
		}
		// bringing the base in never rewrites anyone's commits, so it is the default unless only rebase is allowed
		style := util.Iif(styles.MergeAllowed, string(repo_model.UpdateStyleMerge), string(repo_model.UpdateStyleRebase))
		bar.Fix = queueFix{Kind: "update", Label: tr("inbox.queue_fix_update"), URL: issue.Link() + "/update", Data: map[string]string{"style": style}}
	}
}

// prepareChangesRequested names who asked for changes. Once the author has pushed since, asking them again is the fix
func prepareChangesRequested(ctx *context.Context, issue *issues_model.Issue, headSHA string, isAuthor bool, bar *inboxQueueBar) {
	tr := ctx.Locale.TrString
	reviews, err := issues_model.FindLatestReviews(ctx, issues_model.FindReviewOptions{IssueID: issue.ID, PersonsOwnOnly: true, Types: []issues_model.ReviewType{issues_model.ReviewTypeReject, issues_model.ReviewTypeApprove, issues_model.ReviewTypeComment}})
	if err != nil {
		return
	}
	for _, review := range reviews {
		if review.Type != issues_model.ReviewTypeReject || review.Dismissed || review.LoadReviewer(ctx) != nil {
			continue
		}
		name := review.Reviewer.Name
		bar.Fix = queueFix{Kind: "off", Label: tr("inbox.queue_off_changes_named", name)}
		if isAuthor && review.CommitID != headSHA {
			bar.Fix = queueFix{Kind: "rerequest", Label: tr("inbox.queue_fix_rerequest", name), URL: issue.Repo.Link() + "/issues/request_review", Data: map[string]string{
				"issue_ids": strconv.FormatInt(issue.ID, 10), "id": strconv.FormatInt(review.ReviewerID, 10), "action": "attach",
			}}
		}
		return
	}
}
