// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package markdown

import (
	"context"
	"fmt"
	"strings"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"
)

func state(item *issues_model.Issue) string {
	if item.IsPull && item.PullRequest != nil && item.PullRequest.HasMerged {
		return "merged"
	}
	if item.IsPull && !item.IsClosed && issues_model.HasWorkInProgressPrefix(item.Title) {
		return "draft"
	}
	return string(item.State())
}

func writeReference(ctx context.Context, out *strings.Builder, kind string, item *issues_model.Issue) {
	fmt.Fprintf(out, "- %s [%s#%d %s](%s.md) (%s)\n", kind, text(item.Repo.FullName()), item.Index, text(item.Title), item.HTMLURL(ctx), state(item))
}

func writeBody(out *strings.Builder, content string, limit int) {
	content = strings.ToValidUTF8(content, "�")
	short := util.TruncateStringBytes(content, limit)
	short = strings.ReplaceAll(strings.ReplaceAll(short, "\r\n", "\n"), "\r", "\n")
	out.WriteString("    ")
	out.WriteString(strings.ReplaceAll(short, "\n", "\n    "))
	if len(content) > limit {
		out.WriteString("\n\nTruncated. Follow the source link above for the full text.")
	}
	out.WriteByte('\n')
}

func Work(ctx context.Context, issue *issues_model.Issue, perm *access_model.Permission, doer *user_model.User) (string, error) {
	if err := issue.LoadLabels(ctx); err != nil {
		return "", err
	}
	if err := issue.LoadAssignees(ctx); err != nil {
		return "", err
	}
	if err := issue.LoadMilestone(ctx); err != nil {
		return "", err
	}
	var out strings.Builder
	source := issue.HTMLURL(ctx)
	fmt.Fprintf(&out, "# %s#%d %s\n\n", text(issue.Repo.FullName()), issue.Index, text(issue.Title))
	fmt.Fprintf(&out, "[Full conversation](%s)", source)
	if perm.CanRead(unit.TypeCode) {
		fmt.Fprintf(&out, " · [Repository index](%s/llms.txt)", issue.Repo.HTMLURL(ctx))
	}
	fmt.Fprintf(&out, "\n\n- State: %s\n- Priority: %s\n", state(issue), issue.PriorityName())
	if issue.DeadlineUnix > 0 {
		fmt.Fprintf(&out, "- Due: %s\n", issue.DeadlineUnix.FormatDate())
	}
	if issue.Milestone != nil {
		fmt.Fprintf(&out, "- Milestone: %s\n", text(issue.Milestone.Name))
	}
	for _, assignee := range issue.Assignees {
		fmt.Fprintf(&out, "- Assignee: @%s\n", text(assignee.Name))
	}
	for _, label := range issue.Labels {
		fmt.Fprintf(&out, "- Label: %s\n", text(label.Name))
	}

	if issue.IsPull {
		pr := issue.PullRequest
		fmt.Fprintf(&out, "- Head: %s\n- Base: %s\n", text(pr.HeadBranch), text(pr.BaseBranch))
		fmt.Fprintf(&out, "- [Readiness](%s/readiness.md) · [Diff](%s/diff.md)\n", source, source)
	} else {
		if err := issue.LoadQuestion(ctx); err != nil {
			return "", err
		}
		if issue.Question.IsAnswered() {
			fmt.Fprintf(&out, "- Question: [accepted answer](%s#issuecomment-%d)\n", source, issue.Question.AnswerCommentID)
		} else if issue.Question != nil {
			out.WriteString("- Question: not answered yet\n")
		}
		meta, err := issues_model.GetIssueTaskMeta(ctx, issue.ID)
		if err != nil {
			return "", err
		}
		if meta.IssueType != "" {
			fmt.Fprintf(&out, "- Type: %s\n", text(meta.IssueType))
		}
		if meta.StartUnix > 0 {
			fmt.Fprintf(&out, "- Start: %s\n", meta.StartUnix.FormatDate())
		}
		if meta.RecurRule != "" {
			fmt.Fprintf(&out, "- Recurrence: %s\n", text(meta.RecurRule))
		}
		parent, children, err := issue_service.SubIssuesVisibleTo(ctx, issue, doer)
		if err != nil {
			return "", err
		}
		if parent != nil {
			writeReference(ctx, &out, "Parent", parent)
		}
		for _, child := range children {
			writeReference(ctx, &out, "Sub-issue", child)
		}
	}
	links, err := issue_service.GetBranchLinks(ctx, issue, perm)
	if err != nil {
		return "", err
	}
	for _, branch := range links.Branches {
		fmt.Fprintf(&out, "- Branch: [%s](%s/src.md/branch/%s)\n", text(branch), issue.Repo.HTMLURL(ctx), util.PathEscapeSegments(branch))
	}
	for _, linked := range links.Linked {
		writeReference(ctx, &out, "Linked by branch", linked)
	}
	if issue.Repo.IsDependenciesEnabled(ctx) {
		blockers, _, err := issue.BlockedByDependencies(ctx, db.ListOptions{Page: 1, PageSize: 25})
		if err != nil {
			return "", err
		}
		for _, blocker := range blockers {
			if blocker.Issue.IsClosed {
				continue
			}
			access, err := access_model.GetDoerRepoPermission(ctx, &blocker.Repository, doer)
			if err != nil {
				return "", err
			}
			if access.CanReadIssuesOrPulls(blocker.Issue.IsPull) {
				blocker.Issue.Repo = &blocker.Repository
				writeReference(ctx, &out, "Blocked by", &blocker.Issue)
			}
		}
	}
	if issue.IsPull {
		stack, err := pull_service.GetStack(ctx, issue.Repo, issue.PullRequest)
		if err != nil {
			return "", err
		}
		if len(stack.Layers) > 0 || stack.Partial {
			fmt.Fprintf(&out, "\n## [Review stack](%s/stack) · [Stack as Markdown](%s/stack.md)\n\n", source, source)
			writeStackNext(&out, stack)
			out.WriteByte('\n')
			for i, layer := range stack.Layers {
				fmt.Fprintf(&out, "%d. [#%d %s](%s/pulls/%d.md)", i+1, layer.Index, text(layer.Title), issue.Repo.HTMLURL(ctx), layer.Index)
				if issues_model.HasWorkInProgressPrefix(layer.Title) {
					out.WriteString(" (draft)")
				}
				out.WriteByte('\n')
			}
		}
	}
	if issue.Content != "" {
		out.WriteString("\n## Description\n\n")
		writeBody(&out, issue.Content, 24*1024)
	}
	comments, err := issues_model.LatestDiscussionComments(ctx, issue.ID, 5)
	if err != nil {
		return "", err
	}
	if len(comments) > 0 {
		out.WriteString("\n## Latest discussion\n")
		for _, comment := range comments {
			comment.Issue = issue
			fmt.Fprintf(&out, "\n[From @%s](%s)\n\n", text(comment.Poster.Name), comment.HTMLURL(ctx))
			writeBody(&out, comment.Content, 4*1024)
		}
	}
	return bounded(out.String(), source), nil
}
