// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"fmt"
	"slices"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"
)

type conversationNextInput struct {
	LinkedIndex                             int64
	Pull, Closed, Author, Writer, Requested bool
	CanMerge, Assigned                      bool
	Conflicted                              bool // the conflict blocker also covers a head that has nothing to merge
	Assignee, QueueURL                      string
	Labels                                  int
	Question                                *issues_model.Question
	Status                                  *pull_service.StatusLine
}

// conversationNextStep is the viewer's own next action. A pull request's Text is its status line and Key only adds to it
type conversationNextStep struct {
	Text                          string
	Key, Actor, Tone, Action, URL string
	Count                         int
	Unresolved                    int
}

func issueNextStep(in conversationNextInput) conversationNextStep {
	step := func(key, actor, tone, action, url string) conversationNextStep {
		return conversationNextStep{Key: "repo.conversation." + key, Actor: actor, Tone: tone, Action: action, URL: url}
	}
	switch {
	case in.Pull:
		return pullNextStep(in)
	case in.Closed:
		return step("closed", "", "quiet", "", "")
	case in.Question.IsAnswered():
		return step("question_answered", "", "quiet", "", "")
	case in.Question != nil:
		return step("question_open", "", "waiting", "repo.issues.create_comment", "#comment-form")
	case in.LinkedIndex > 0:
		return step("linked_open", "", "waiting", "repo.conversation.view_linked", "")
	case in.Assigned:
		return step("assignee_you", "", "yours", "", "")
	case in.Assignee != "":
		return step("assignee", in.Assignee, "waiting", "", "")
	case in.Writer && in.Labels == 0:
		return step("triage", "", "yours", "repo.conversation.edit_details", "#conversation-details")
	default:
		return step("discussion", "", "waiting", "repo.issues.create_comment", "#comment-form")
	}
}

// pullNextStep only picks whose turn it is and the button, the sentence is the status line
func pullNextStep(in conversationNextInput) conversationNextStep {
	step := func(tone, action, url string) conversationNextStep {
		return conversationNextStep{Tone: tone, Action: action, URL: url}
	}
	yours := util.Iif(in.Author, "yours", "waiting")
	code := in.Status.Code
	switch code {
	case pull_service.StatusMerged, string(pull_service.BlockerClosed):
		return step("quiet", "", "")
	case pull_service.StatusQueued:
		return step("waiting", "repo.pulls.merge_queue.title", in.QueueURL)
	}
	if in.Requested && !(in.Author && code == string(pull_service.BlockerChecksFailing)) {
		return step("yours", "repo.conversation.review", "files")
	}
	switch pull_service.ReadinessBlocker(code) {
	case pull_service.BlockerChecksFailing:
		return step(yours, "repo.conversation.failing_log", util.IfZero(in.Status.LogURL, "#conversation-checks"))
	case pull_service.BlockerChangesRequested:
		return step(yours, util.Iif(in.Author, "repo.conversation.answer", ""), "#comment-form")
	case pull_service.BlockerDraft:
		return step(yours, "", "")
	case pull_service.BlockerConflict:
		if !in.Conflicted {
			return step(yours, "repo.conversation.merge_requirements", "#pull-merge-box")
		}
		return step(yours, "repo.conversation.how_to_fix", "#pull-conflict-help")
	case pull_service.BlockerChecksPending, pull_service.BlockerChecking:
		return step("waiting", "", "")
	case pull_service.BlockerApprovals, pull_service.BlockerReviewRequests, pull_service.BlockerCodeOwners, pull_service.BlockerPathReviews:
		return step("waiting", util.Iif(in.Writer && !in.Author, "repo.conversation.review", ""), "files")
	case pull_service.BlockerPrivatePublish:
		return step("ready", "repo.private.publish", "#private-publish")
	case pull_service.StatusLeftQueue:
		if in.Status.LogURL != "" {
			return step(yours, "repo.conversation.failing_log", in.Status.LogURL)
		}
		return step(yours, "repo.conversation.merge_requirements", "#pull-merge-box")
	case pull_service.StatusReady:
		return step("ready", util.Iif(in.CanMerge, "repo.conversation.merge", ""), "#pull-merge-box")
	default:
		return step("waiting", "repo.conversation.merge_requirements", "#pull-merge-box")
	}
}

type conversationSummary struct {
	Next                      conversationNextStep
	Checks                    []*git_model.CommitStatus
	Failing, Pending, Passing int
	ReviewCount               int
	Reviews                   issues_model.ReviewList
	Linked                    []*issues_model.Issue
	Branches                  []string
	CompareLinks              map[string]string
	CompareTargets            issues_model.IssueList
}

func prepareIssueConversation(ctx *context.Context, issue *issues_model.Issue, meta *IssuePageMetaData, pr *pullRequestViewInfo) {
	summary := &conversationSummary{}
	unresolved := 0
	in := conversationNextInput{Pull: issue.IsPull, Closed: issue.IsClosed, Author: ctx.IsSigned && issue.IsPoster(ctx.Doer.ID), Writer: ctx.Repo.Permission.CanWriteIssuesOrPulls(issue.IsPull), Labels: len(issue.Labels)}
	if err := issue.LoadQuestion(ctx); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	in.Question = issue.Question
	if len(issue.Assignees) > 0 {
		in.Assignee = issue.Assignees[0].GetDisplayName()
		in.Assigned = ctx.IsSigned && slices.ContainsFunc(issue.Assignees, func(u *user_model.User) bool { return u.ID == ctx.Doer.ID })
	}
	seen := map[int64]bool{}
	links, err := issue_service.GetBranchLinks(ctx, issue, &ctx.Repo.Permission)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	summary.Branches = links.Branches
	if pulls := ctx.Repo.PullRequestCtx; len(links.Branches) > 0 && !issue.IsClosed && pulls != nil && pulls.SameRepo() && pulls.CanCreateNewPull() {
		summary.CompareLinks = make(map[string]string)
		for _, branch := range links.Branches {
			if branch != pulls.DefaultTargetBranch() {
				summary.CompareLinks[branch] = pulls.MakeDefaultCompareLink(branch) + "?expand=1"
			}
		}
	}
	for _, linked := range links.Linked {
		if linked.PullRequest != nil {
			head := linked.PullRequest.HeadBranch
			delete(summary.CompareLinks, head)
			if len(summary.CompareLinks) > 0 && !linked.IsClosed && slices.Contains(links.Branches, head) && head != ctx.Repo.PullRequestCtx.DefaultTargetBranch() {
				summary.CompareTargets = append(summary.CompareTargets, linked)
			}
		}
		seen[linked.ID] = true
		summary.Linked = append(summary.Linked, linked)
	}
	for _, c := range issue.Comments {
		if issues_model.CommentTypeIsRef(c.Type) {
			if err := c.LoadRefIssue(ctx); err != nil {
				if issues_model.IsErrIssueNotExist(err) {
					continue
				}
				ctx.ServerErrorAuto(err)
				return
			}
		}
		if c.RefIssue != nil && c.RefIssue.ID != issue.ID && !seen[c.RefIssue.ID] {
			seen[c.RefIssue.ID] = true
			summary.Linked = append(summary.Linked, c.RefIssue)
		}
	}
	if issue.IsPull {
		pull := issue.PullRequest
		refs, err := pull.ResolveCrossReferences(ctx)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		for _, ref := range refs {
			if seen[ref.IssueID] {
				continue
			}
			if err := ref.LoadIssue(ctx); err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			target := ref.Issue
			if err := target.LoadRepo(ctx); err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			permission := ctx.Repo.Permission
			if target.RepoID != issue.RepoID {
				permission, err = access_model.GetDoerRepoPermission(ctx, target.Repo, ctx.Doer)
				if err != nil {
					ctx.ServerErrorAuto(err)
					return
				}
			}
			if permission.CanReadIssuesOrPulls(target.IsPull) {
				seen[target.ID] = true
				summary.Linked = append(summary.Linked, target)
			}
		}
		if in.Status, err = pull_service.LoadStatusLine(ctx, ctx.Doer, pull); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		in.Conflicted = pull.IsFilesConflicted()

		reviews, err := issues_model.FindReviews(ctx, issues_model.FindReviewOptions{IssueID: issue.ID})
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		reviewIDs := make([]int64, 0, len(reviews))
		for _, review := range reviews {
			reviewIDs = append(reviewIDs, review.ID)
		}
		agentReviews, err := issues_model.AgentReviewIDs(ctx, reviewIDs)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		summary.ReviewCount, summary.Reviews = conversationReviews(reviews, agentReviews)
		if err := summary.Reviews.LoadReviewers(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if err := summary.Reviews.LoadReviewersTeams(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		for _, reviewer := range meta.ReviewersData.CurrentPullReviewers {
			for _, review := range summary.Reviews {
				if review.ReviewerID == reviewer.ItemID && review.OriginalAuthorID == 0 && review.ReviewerTeamID == 0 {
					reviewer.Review = review
					reviewer.Requested = review.Type == issues_model.ReviewTypeRequest
					reviewer.CanChange = meta.ReviewersData.CanChooseReviewer || (ctx.IsSigned && ctx.Doer.ID == review.ReviewerID &&
						(review.Type == issues_model.ReviewTypeRequest || (review.Type == issues_model.ReviewTypeApprove && !issue.IsClosed && !pull.HasMerged && !issue.Repo.IsArchived)))
					reviewer.CanBeDismissed = ctx.Repo.Permission.IsAdmin() && !issue.IsClosed && !pull.HasMerged && !review.Dismissed &&
						(review.Type == issues_model.ReviewTypeApprove || review.Type == issues_model.ReviewTypeReject)
					break
				}
			}
			if reviewer.Requested && reviewer.User != nil && ctx.IsSigned && reviewer.User.ID == ctx.Doer.ID {
				in.Requested = true
			}
		}
		comments, err := issues_model.FindComments(ctx, &issues_model.FindCommentsOptions{IssueID: issue.ID, Type: issues_model.CommentTypeCode})
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		unresolved = conversationUnresolvedCount(comments, reviews)

		if box := pr.MergeBoxData; box != nil {
			in.QueueURL = box.MergeQueueLink
			in.CanMerge = box.hasPermToMerge && box.canMergeNow
			if box.StatusCheckData != nil {
				summary.Checks = box.StatusCheckData.PullCommitStatuses
				summary.Pending = box.StatusCheckData.count(statusCheckExpected)
				for _, status := range summary.Checks {
					switch {
					case status.State.IsFailure() || status.State.IsError():
						summary.Failing++
					case status.State.IsSuccess():
						summary.Passing++
					case status.State.IsSkipped(): // it won't report again
					default:
						summary.Pending++
					}
				}
			}
		}
	}
	var nextPull *issues_model.Issue
	if !issue.IsPull && !issue.IsClosed && issue.Question == nil {
		for _, linked := range summary.Linked {
			if !linked.IsPull || linked.IsClosed {
				continue
			}
			if !issues_model.HasWorkInProgressPrefix(linked.Title) {
				nextPull = linked
				break
			}
			if nextPull == nil {
				nextPull = linked
			}
		}
		if nextPull != nil {
			in.LinkedIndex = nextPull.Index
		}
	}
	summary.Next = issueNextStep(in)
	if pr != nil && pr.stack.Next != nil {
		next := pr.stack.Next
		switch {
		case issue.PullRequest.HasMerged:
			summary.Next = conversationNextStep{Key: "repo.pulls.stack.merged_next", Count: int(next.Index), Tone: "waiting", Action: "repo.pulls.stack.continue", URL: issue.Link() + "/stack"}
		case next.Action != api.StackReview && next.Index == issue.Index:
			key, branch := "repo.pulls.stack.old_target", issue.PullRequest.BaseBranch
			switch next.Action {
			case api.StackWait:
				key = "repo.pulls.stack.wait"
			case api.StackRebase:
				key, branch = "repo.pulls.stack.rebase", next.Base
			}
			summary.Next = conversationNextStep{Key: key, Actor: branch, Tone: "waiting", Action: "repo.pulls.stack.continue", URL: issue.Link() + "/stack"}
		case next.Index != issue.Index && summary.Next.Tone == "ready":
			summary.Next = conversationNextStep{Key: "repo.pulls.stack.first", Count: int(next.Index), Tone: "waiting", Action: "repo.conversation.view_linked", URL: fmt.Sprintf("%s/pulls/%d", ctx.Repo.RepoLink, next.Index)}
		}
	} else if issue.IsPull && issue.PullRequest.HasMerged && len(links.Linked) == 1 && !links.Linked[0].IsClosed {
		task := links.Linked[0]
		summary.Next = conversationNextStep{Key: "repo.conversation.linked_issue_open", Count: int(task.Index), Tone: "waiting", Action: "repo.conversation.view_issue", URL: task.Link()}
	}
	if summary.Next.Action == "repo.conversation.merge" {
		if link, err := privatePublishLink(ctx, issue); err != nil {
			ctx.ServerErrorAuto(err)
			return
		} else if link != "" {
			summary.Next.Key, summary.Next.Action, summary.Next.URL = "repo.private.publish_next", "repo.private.publish", link
		}
	}
	summary.Next.Unresolved = unresolved
	if nextPull != nil {
		if issues_model.HasWorkInProgressPrefix(nextPull.Title) {
			summary.Next.Key = "repo.conversation.linked_draft"
		}
		summary.Next.Count = int(nextPull.Index)
		summary.Next.URL = nextPull.Link()
	} else if len(summary.CompareLinks) == 1 {
		for branch, link := range summary.CompareLinks {
			summary.Next = conversationNextStep{Key: "repo.issues.task_branch_compare", Actor: branch, Tone: "yours", Action: "action.compare_branch", URL: link}
		}
	}
	if summary.Next.URL == "files" {
		summary.Next.URL = issue.Link() + "/files"
	}
	if in.Status != nil {
		summary.Next.Text = in.Status.Text(ctx.Locale)
	}
	ctx.Data["Conversation"] = summary
}

func conversationReviews(reviews issues_model.ReviewList, agentReviews container.Set[int64]) (int, issues_model.ReviewList) {
	type reviewerKey struct {
		user, team, original int64
		name                 string
	}
	latest := map[reviewerKey]*issues_model.Review{}
	count := 0
	for _, review := range reviews {
		switch review.Type {
		case issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment:
			count++
		case issues_model.ReviewTypeRequest:
		default:
			continue
		}
		key := reviewerKey{user: review.ReviewerID, team: review.ReviewerTeamID, original: review.OriginalAuthorID}
		if review.OriginalAuthorID != 0 {
			key.user = 0
			if review.OriginalAuthorID == user_model.GhostUserID {
				key.name = review.OriginalAuthor
			}
		}
		previous := latest[key]
		// a person's own review deletes their request, so one that survives means they still owe a review
		if review.Type == issues_model.ReviewTypeRequest {
			latest[key] = review
			continue
		}
		if previous != nil && previous.Type == issues_model.ReviewTypeRequest {
			continue
		}
		// an agent working with a person's token never replaces that person's own standing decision
		if previous != nil && agentReviews.Contains(review.ID) && !agentReviews.Contains(previous.ID) && !previous.Dismissed &&
			(previous.Type == issues_model.ReviewTypeApprove || previous.Type == issues_model.ReviewTypeReject) {
			continue
		}
		// comment reviews do not replace the decision used by GetReviewByIssueIDAndUserID
		if previous != nil {
			if review.Type == issues_model.ReviewTypeComment && previous.Type != issues_model.ReviewTypeComment {
				continue
			}
			if review.ID <= previous.ID && !(previous.Type == issues_model.ReviewTypeComment && review.Type != issues_model.ReviewTypeComment) {
				continue
			}
		}
		latest[key] = review
	}
	result := make(issues_model.ReviewList, 0, len(latest))
	for _, review := range latest {
		result = append(result, review)
	}
	slices.SortFunc(result, func(a, b *issues_model.Review) int { return cmp.Compare(a.ID, b.ID) })
	return count, result
}

func conversationUnresolvedCount(comments issues_model.CommentList, reviews issues_model.ReviewList) int {
	submitted := map[int64]bool{}
	for _, review := range reviews {
		submitted[review.ID] = review.Type == issues_model.ReviewTypeApprove || review.Type == issues_model.ReviewTypeReject || review.Type == issues_model.ReviewTypeComment
	}
	type threadKey struct {
		review int64
		path   string
		line   int64
	}
	threads := map[threadKey]*issues_model.Comment{}
	for _, comment := range comments {
		if !submitted[comment.ReviewID] {
			continue
		}
		key := threadKey{review: comment.ReviewID, path: comment.TreePath, line: comment.Line}
		if previous := threads[key]; previous == nil || comment.ID < previous.ID {
			threads[key] = comment
		}
	}
	count := 0
	for _, thread := range threads {
		if !thread.IsResolved() {
			count++
		}
	}
	return count
}
