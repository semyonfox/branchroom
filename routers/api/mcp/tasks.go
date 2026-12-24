// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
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

var taskFieldNames = func() []string {
	t := reflect.TypeFor[taskFields]()
	names := make([]string, 0, t.NumField())
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		names = append(names, name)
	}
	return names
}()

func addTaskTools(s *mcp.Server, c *client) {
	mcp.AddTool(s, &mcp.Tool{Name: "task", Description: "read, create, update, sub_list/add/remove, fields, list_views, rollover_milestone, inbox_settle, pr_update (base, draft, reviewers), agent_runs/cancel/retry, workflow_cancel/rerun."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		Action string         `json:"action"`
		Fields map[string]any `json:"fields,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		var f taskFields
		for name := range a.Fields {
			if !slices.Contains(taskFieldNames, name) {
				return result("", fmt.Errorf("unknown field %q", name))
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
			if f.Index <= 0 {
				return result("", errors.New("index must be positive"))
			}
			path := fmt.Sprintf("%s/issues/%d", repoPath, f.Index)
			var bundle struct {
				Issue        api.Issue      `json:"issue"`
				SubIssues    []api.IssueRef `json:"sub_issues"`
				Dependencies []api.Issue    `json:"dependencies"`
				Comments     []api.Comment  `json:"comments"`
			}
			for _, part := range []struct {
				suffix string
				target any
			}{
				{"", &bundle.Issue},
				{"/sub_issues", &bundle.SubIssues},
				{"/dependencies", &bundle.Dependencies},
				{"/comments", &bundle.Comments},
			} {
				text, err := c.json(ctx, "GET", path+part.suffix, nil)
				if err != nil {
					return result("", err)
				}
				if err := json.Unmarshal([]byte(text), part.target); err != nil {
					return result("", err)
				}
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
			if f.Index <= 0 {
				return result("", errors.New("index must be positive"))
			}
			if f.ParentIndex != nil {
				return result("", errors.New("parent_index only applies to create, use sub_add and sub_remove on the parent"))
			}
			if len(f.CustomFields) > 0 {
				// all field values apply or none, so they go first and stop the update when invalid
				if _, err := c.json(ctx, "PATCH", fmt.Sprintf("%s/issues/%d/fields", repoPath, f.Index), fieldValues(f.CustomFields)); err != nil {
					return result("", err)
				}
			}
			if f.Labels != nil {
				// labels use a separate request, so reject invalid task fields before replacing them
				var meta issues_model.IssueTaskMeta
				if err := meta.SetFields(f.IssueType, f.RecurRule, f.StartDate); err != nil {
					return result("", err)
				}
				if f.DueDate != nil {
					if _, err := common.ApplyAPIDeadlineTimestamp(new(timeutil.TimeStamp), optional.Some(f.DueDate), nil); err != nil {
						return result("", err)
					}
				}
				labels := make([]any, len(f.Labels))
				for i, id := range f.Labels {
					labels[i] = id
				}
				if _, err := c.json(ctx, "PUT", fmt.Sprintf("%s/issues/%d/labels", repoPath, f.Index), api.IssueLabelsOption{Labels: labels}); err != nil {
					return result("", err)
				}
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
			if f.TargetID > 0 {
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
