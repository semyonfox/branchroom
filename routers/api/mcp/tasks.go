// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/routers/common"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type taskFields struct {
	Page        int      `json:"page,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	Repo        string   `json:"repo,omitempty"`
	Index       int64    `json:"index,omitempty"`
	Title       string   `json:"title,omitempty"`
	Body        *string  `json:"body,omitempty"`
	State       *string  `json:"state,omitempty"`
	Priority    string   `json:"priority,omitempty"`
	Assignees   []string `json:"assignees,omitempty"`
	Labels      []int64  `json:"labels,omitempty"`
	Milestone   *int64   `json:"milestone,omitempty"`
	Projects    *[]int64 `json:"projects,omitempty"`
	DueDate     *string  `json:"due_date,omitempty"`
	ParentIndex *int64   `json:"parent_index,omitempty"`
	SubIndex    int64    `json:"sub_index,omitempty"`
	Items       []int64  `json:"items,omitempty"`
	IssueType   *string  `json:"issue_type,omitempty"`
	RecurRule   *string  `json:"recur_rule,omitempty"`
	StartDate   *string  `json:"start_date,omitempty"`
	MilestoneID int64    `json:"milestone_id,omitempty"`
	TargetID    int64    `json:"target_milestone_id,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	IsQuestion  *bool    `json:"is_question,omitempty"`
	AnswerID    *int64   `json:"answer_comment_id,omitempty"`
	Base        string   `json:"base,omitempty"`
	Draft       *bool    `json:"draft,omitempty"`
	Reviewers   []string `json:"reviewers,omitempty"`
	RunID       int64    `json:"run_id,omitempty"`
	// custom field values by field name, an empty value clears the field
	CustomFields map[string]string `json:"custom_fields,omitempty"`
}

const issueFields = "owner repo title body priority assignees labels milestone projects due_date issue_type recur_rule start_date is_question custom_fields"

var taskFieldNames = map[string]string{
	"read":               "owner repo index page limit",
	"create":             issueFields + " parent_index",
	"update":             issueFields + " index state answer_comment_id",
	"pr_update":          "owner repo index title body state base draft reviewers",
	"fields":             "owner repo",
	"list_views":         "owner repo",
	"sub_list":           "owner repo index",
	"sub_add":            "owner repo index sub_index",
	"sub_remove":         "owner repo index sub_index",
	"rollover_milestone": "owner repo milestone_id target_milestone_id",
	"inbox_settle":       "items state reason priority",
	"agent_runs":         "owner repo index",
	"agent_cancel":       "owner repo index run_id",
	"agent_retry":        "owner repo index run_id",
	"workflow_cancel":    "owner repo run_id",
	"workflow_rerun":     "owner repo run_id",
}

func addTaskTools(s *mcp.Server, c *client) {
	mcp.AddTool(s, &mcp.Tool{Name: "task", Description: "read, create, update, sub_list/add/remove, fields, list_views, rollover_milestone, inbox_settle, pr_update (base, draft, reviewers), agent_runs/cancel/retry, workflow_cancel/rerun."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		Action string         `json:"action"`
		Fields map[string]any `json:"fields,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		var f taskFields
		allowed := strings.Fields(taskFieldNames[a.Action])
		if len(allowed) == 0 {
			return result("", fmt.Errorf("unknown action %q", a.Action))
		}
		for name, value := range a.Fields {
			if !slices.Contains(allowed, name) {
				return result("", fmt.Errorf("unknown field %q for %s", name, a.Action))
			}
			if value == nil {
				return result("", fmt.Errorf("%s cannot be null", name))
			}
		}
		if len(a.Fields) > 0 {
			raw, err := json.Marshal(a.Fields)
			if err != nil {
				return result("", err)
			}
			if err := json.Unmarshal(raw, &f); err != nil {
				return result("", err)
			}
		}
		if slices.Contains(allowed, "index") && f.Index <= 0 {
			return result("", errors.New("index must be positive"))
		}
		if slices.Contains(allowed, "sub_index") && f.SubIndex <= 0 {
			return result("", errors.New("sub_index must be positive"))
		}
		if slices.Contains(allowed, "run_id") && f.RunID <= 0 {
			return result("", errors.New("run_id must be positive"))
		}
		if (a.Action == "update" || a.Action == "pr_update") && len(a.Fields) == 3 && f.Owner != "" && f.Repo != "" {
			return result("", errors.New("provide at least one field to update"))
		}
		var prio *int
		if f.Priority != "" {
			p, ok := issues_model.ParsePriority(f.Priority)
			if !ok {
				return result("", fmt.Errorf("invalid priority %q", f.Priority))
			}
			prio = &p
		}
		if a.Action == "inbox_settle" {
			inboxAct := f.Reason
			if f.State != nil && *f.State != "" {
				inboxAct = *f.State
			}
			opts := api.InboxStateOptions{Items: f.Items, Action: inboxAct, Reason: f.Reason, Priority: prio}
			text, err := c.json(ctx, "POST", "/api/v1/user/inbox/state", opts)
			return result(text, err)
		}
		repoPath, err := (repository{Owner: f.Owner, Repo: f.Repo}).path()
		if err != nil {
			return result("", err)
		}
		switch a.Action {
		case "read":
			path := fmt.Sprintf("%s/issues/%d", repoPath, f.Index)
			var bundle struct {
				Issue             api.Issue      `json:"issue"`
				SubIssues         []api.IssueRef `json:"sub_issues"`
				DependenciesTotal int64          `json:"dependencies_total"`
				CommentsTotal     int64          `json:"comments_total"`
				Dependencies      []api.Issue    `json:"dependencies"`
				Comments          []api.Comment  `json:"comments"`
			}
			if err := c.readParts(ctx, path, f.Page, f.Limit,
				part{"", &bundle.Issue, nil},
				part{"/sub_issues", &bundle.SubIssues, nil},
				part{"/dependencies", &bundle.Dependencies, &bundle.DependenciesTotal},
				part{"/comments", &bundle.Comments, &bundle.CommentsTotal},
			); err != nil {
				return result("", err)
			}
			text, err := json.Marshal(bundle)
			return result(string(text), err)
		case "create":
			opts := api.CreateIssueOption{
				Title:       f.Title,
				Assignees:   f.Assignees,
				Labels:      f.Labels,
				Priority:    prio,
				ParentIndex: f.ParentIndex,
			}
			if f.IssueType != nil {
				opts.IssueType = *f.IssueType
			}
			if f.RecurRule != nil {
				opts.RecurRule = *f.RecurRule
			}
			if f.StartDate != nil {
				opts.StartDate = *f.StartDate
			}
			if f.Body != nil {
				opts.Body = *f.Body
			}
			if f.Milestone != nil {
				opts.Milestone = *f.Milestone
			}
			if f.IsQuestion != nil {
				opts.IsQuestion = *f.IsQuestion
			}
			if f.Projects != nil {
				opts.Projects = *f.Projects
			}
			if f.DueDate != nil && *f.DueDate != "" {
				d := *f.DueDate
				opts.Deadline = optional.Some(&d)
			}
			text, err := c.json(ctx, "POST", repoPath+"/issues", opts)
			if err != nil || len(f.CustomFields) == 0 {
				return result(text, err)
			}
			var created api.Issue
			if err := json.Unmarshal([]byte(text), &created); err != nil {
				return result("", err)
			}
			if _, err := c.json(ctx, "PATCH", fmt.Sprintf("%s/issues/%d/fields", repoPath, created.Index), fieldValues(f.CustomFields)); err != nil {
				return result("", fmt.Errorf("created issue %d but could not set its fields: %w", created.Index, err))
			}
			text, err = c.json(ctx, "GET", fmt.Sprintf("%s/issues/%d", repoPath, created.Index), nil)
			return result(text, err)
		case "update":
			if len(f.CustomFields) > 0 || f.Labels != nil {
				if f.State != nil && *f.State != "open" && *f.State != "closed" {
					return result("", errors.New("state must be open or closed"))
				}
				var meta issues_model.IssueTaskMeta
				if err := meta.SetFields(f.IssueType, f.RecurRule, f.StartDate); err != nil {
					return result("", err)
				}
				if f.DueDate != nil {
					if _, err := common.ApplyAPIDeadlineTimestamp(new(timeutil.TimeStamp), optional.Some(f.DueDate), nil); err != nil {
						return result("", err)
					}
				}
			}
			var applied []string
			if len(f.CustomFields) > 0 {
				// all field values apply or none, so they go first and stop the update when invalid
				if _, err := c.json(ctx, "PATCH", fmt.Sprintf("%s/issues/%d/fields", repoPath, f.Index), fieldValues(f.CustomFields)); err != nil {
					return result("", err)
				}
				applied = append(applied, "custom fields")
			}
			if f.Labels != nil {
				labels := make([]any, len(f.Labels))
				for i, id := range f.Labels {
					labels[i] = id
				}
				if _, err := c.json(ctx, "PUT", fmt.Sprintf("%s/issues/%d/labels", repoPath, f.Index), api.IssueLabelsOption{Labels: labels}); err != nil {
					if len(applied) > 0 {
						return result("", fmt.Errorf("updated custom fields but could not replace labels: %w", err))
					}
					return result("", err)
				}
				applied = append(applied, "labels")
			}
			opts := api.EditIssueOption{
				Title:     f.Title,
				Body:      f.Body,
				State:     f.State,
				Priority:  prio,
				IssueType: f.IssueType,
				RecurRule: f.RecurRule,
				StartDate: f.StartDate,
				Assignees: f.Assignees,
				Milestone: f.Milestone,
				Projects:  f.Projects,

				IsQuestion:      f.IsQuestion,
				AnswerCommentID: f.AnswerID,
			}
			if f.DueDate != nil {
				d := *f.DueDate
				opts.Deadline = optional.Some(&d)
			}
			text, err := c.json(ctx, "PATCH", fmt.Sprintf("%s/issues/%d", repoPath, f.Index), opts)
			if err != nil && len(applied) > 0 {
				return result("", fmt.Errorf("updated %s but could not finish the issue update: %w", strings.Join(applied, " and "), err))
			}
			return result(text, err)
		case "sub_list":
			text, err := c.json(ctx, "GET", fmt.Sprintf("%s/issues/%d/sub_issues", repoPath, f.Index), nil)
			return result(text, err)
		case "sub_add":
			text, err := c.json(ctx, "POST", fmt.Sprintf("%s/issues/%d/sub_issues", repoPath, f.Index), api.AddSubIssueOption{SubIssueIndex: f.SubIndex})
			return result(text, err)
		case "sub_remove":
			text, err := c.json(ctx, "DELETE", fmt.Sprintf("%s/issues/%d/sub_issues/%d", repoPath, f.Index, f.SubIndex), nil)
			return result(text, err)
		case "fields":
			text, err := c.json(ctx, "GET", repoPath+"/issue_fields", nil)
			return result(text, err)
		case "list_views":
			text, err := c.json(ctx, "GET", repoPath+"/issues/saved_views", nil)
			return result(text, err)
		case "rollover_milestone":
			if f.MilestoneID <= 0 {
				return result("", errors.New("milestone_id must be positive"))
			}
			u := fmt.Sprintf("%s/milestones/%d/rollover", repoPath, f.MilestoneID)
			if _, provided := a.Fields["target_milestone_id"]; provided {
				if f.TargetID <= 0 {
					return result("", errors.New("target_milestone_id must be positive"))
				}
				u += fmt.Sprintf("?target_milestone_id=%d", f.TargetID)
			}
			text, err := c.json(ctx, "POST", u, nil)
			return result(text, err)
		case "pr_update":
			return result(c.updatePull(ctx, repoPath, f))
		case "agent_runs":
			return result(c.json(ctx, "GET", fmt.Sprintf("%s/issues/%d/agent_runs", repoPath, f.Index), nil))
		case "agent_cancel", "agent_retry":
			path := fmt.Sprintf("%s/issues/%d/agent_runs", repoPath, f.Index)
			if _, err := c.json(ctx, "POST", fmt.Sprintf("%s/%d/%s", path, f.RunID, strings.TrimPrefix(a.Action, "agent_")), nil); err != nil {
				return result("", err)
			}
			return result(c.json(ctx, "GET", path, nil))
		case "workflow_cancel", "workflow_rerun":
			return result(c.json(ctx, "POST", fmt.Sprintf("%s/actions/runs/%d/%s", repoPath, f.RunID, strings.TrimPrefix(a.Action, "workflow_")), nil))
		default:
			return result("", fmt.Errorf("unknown action %q", a.Action))
		}
	})
}

func (c *client) updatePull(ctx context.Context, repoPath string, f taskFields) (string, error) {
	path := fmt.Sprintf("%s/pulls/%d", repoPath, f.Index)
	if f.Draft != nil {
		if f.Title == "" {
			text, err := c.json(ctx, "GET", path, nil)
			if err != nil {
				return "", err
			}
			var pr api.PullRequest
			if err := json.Unmarshal([]byte(text), &pr); err != nil {
				return "", err
			}
			f.Title = pr.Title
		}
		title, isDraft := issues_model.CutWorkInProgressPrefix(f.Title)
		if !*f.Draft {
			f.Title = strings.TrimSpace(title)
		} else if !isDraft {
			f.Title = setting.Repository.PullRequest.WorkInProgressPrefixes[0] + " " + f.Title
		}
	}
	text, err := c.json(ctx, "PATCH", path, api.EditPullRequestOption{Title: f.Title, Body: f.Body, Base: f.Base, State: f.State})
	if err != nil || len(f.Reviewers) == 0 {
		return text, err
	}
	if _, err := c.json(ctx, "POST", path+"/requested_reviewers", api.PullReviewRequestOptions{Reviewers: f.Reviewers}); err != nil {
		return "", fmt.Errorf("updated the PR but could not request reviews: %w", err)
	}
	return c.json(ctx, "GET", path, nil)
}

func fieldValues(values map[string]string) api.SetIssueFieldsOption {
	opts := api.SetIssueFieldsOption{Fields: make([]api.SetIssueFieldValue, 0, len(values))}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		opts.Fields = append(opts.Fields, api.SetIssueFieldValue{Field: name, Value: values[name]})
	}
	return opts
}
