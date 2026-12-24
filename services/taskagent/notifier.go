// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package taskagent

import (
	"context"

	actions_model "gitea.dev/models/actions"
	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	notify_service "gitea.dev/services/notify"
)

func init() {
	notify_service.RegisterNotifier(&notifier{})
}

type notifier struct {
	notify_service.NullNotifier
}

func (*notifier) IssueChangeAssignee(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, assignee *user_model.User, removed bool, _ *issues_model.Comment) {
	if issue.IsPull || assignee == nil || !assignee.IsTypeBot() {
		return
	}
	agent, err := branchroom_model.GetTaskAgentByUser(ctx, issue.RepoID, assignee.ID)
	if err != nil || agent == nil {
		if err != nil {
			log.Error("GetTaskAgentByUser: %v", err)
		}
		return
	}
	if !removed {
		if err := Start(ctx, doer, issue, agent); err != nil {
			log.Error("start agent %d on issue %d: %v", agent.ID, issue.ID, err)
		}
		return
	}
	run, err := branchroom_model.GetAgentRun(ctx, issue.ID, agent.ID)
	if err != nil || run == nil || !run.Status.IsActive() {
		return
	}
	stopped, err := stop(ctx, run, branchroom_model.AgentRunCancelled, "unassigned by "+doer.Name)
	if err != nil {
		log.Error("cancel agent run %d: %v", run.ID, err)
	}
	if stopped {
		recordStop(ctx, run, doer)
	}
}

// IssueChangeStatus stops agents whose issue someone else closed. An agent may close its own issue and still report.
func (*notifier) IssueChangeStatus(ctx context.Context, doer *user_model.User, _ string, issue *issues_model.Issue, _ *issues_model.Comment, isClosed bool) {
	if issue.IsPull || !isClosed {
		return
	}
	runs, err := branchroom_model.GetAgentRunsByIssue(ctx, issue.ID)
	if err != nil {
		log.Error("GetAgentRunsByIssue: %v", err)
		return
	}
	for _, run := range runs {
		if !run.Status.IsActive() {
			continue
		}
		if agent, err := branchroom_model.GetTaskAgentByID(ctx, run.RepoID, run.AgentID); err == nil && agent.UserID == doer.ID {
			continue
		}
		if _, err := stop(ctx, run, branchroom_model.AgentRunCancelled, "issue closed by "+doer.Name); err != nil {
			log.Error("cancel agent run %d: %v", run.ID, err)
		}
	}
}

// WorkflowRunStatusUpdate settles runs whose workflow ended without the agent finishing them
func (*notifier) WorkflowRunStatusUpdate(ctx context.Context, _ *repo_model.Repository, _ *user_model.User, run *actions_model.ActionRun) {
	Settle(ctx, run)
}

// Settle ends the agent runs of a finished workflow run. Doing it again changes nothing
func Settle(ctx context.Context, run *actions_model.ActionRun) {
	if !run.Status.IsDone() {
		return
	}
	runs, err := branchroom_model.GetActiveAgentRunsByActionRun(ctx, run.ID)
	if err != nil {
		log.Error("GetActiveAgentRunsByActionRun: %v", err)
		return
	}
	for _, agentRun := range runs {
		if agentRun.Status == branchroom_model.AgentRunNeedsInput {
			// the question stays visible, a retry starts a fresh run with a fresh token
			if err := branchroom_model.RevokeAgentRunToken(ctx, agentRun); err != nil {
				log.Error("revoke agent run token %d: %v", agentRun.ID, err)
			}
			continue
		}
		status, message := branchroom_model.AgentRunFailed, "the workflow run ended with "+run.Status.String()
		if run.Status.IsSuccess() {
			status, message = branchroom_model.AgentRunDone, ""
		}
		if _, err := stop(ctx, agentRun, status, message); err != nil {
			log.Error("settle agent run %d: %v", agentRun.ID, err)
		}
	}
}
