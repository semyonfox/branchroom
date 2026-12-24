// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package taskagent starts a connected agent's workflow when an issue is assigned to it
package taskagent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"gitea.dev/actionslib/pkg/model"
	actions_model "gitea.dev/models/actions"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/reqctx"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/audit"
)

// tokenLifetime bounds how long an agent can act after it claims its token
const tokenLifetime = 2 * time.Hour

func lockKey(issueID int64) string {
	return "task-agent-run-" + strconv.FormatInt(issueID, 10)
}

// Connect lets a bot account that can be assigned in the repository start the workflow
func Connect(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, username, workflowID, ref string) (*branchroom_model.TaskAgent, error) {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" || workflowID != path.Base(workflowID) || !(strings.HasSuffix(workflowID, ".yml") || strings.HasSuffix(workflowID, ".yaml")) {
		return nil, util.NewInvalidArgumentErrorf("workflow must be a file name like agent.yml")
	}
	bot, err := user_model.GetUserByName(ctx, strings.TrimSpace(username))
	if err != nil {
		if user_model.IsErrUserNotExist(err) {
			return nil, util.NewInvalidArgumentErrorf("account %q does not exist", username)
		}
		return nil, err
	}
	if !bot.IsTypeBot() || !bot.IsActive || bot.ProhibitLogin {
		return nil, util.NewInvalidArgumentErrorf("agents must be active bot accounts")
	}
	if perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, bot); err != nil {
		return nil, err
	} else if !perm.CanWrite(unit.TypeIssues) {
		return nil, util.NewInvalidArgumentErrorf("give %s write access to issues first", bot.Name)
	}
	agent := &branchroom_model.TaskAgent{RepoID: repo.ID, UserID: bot.ID, WorkflowID: workflowID, Ref: strings.TrimSpace(ref), CreatedByID: doer.ID}
	if err := branchroom_model.CreateTaskAgent(ctx, agent); err != nil {
		return nil, err
	}
	audit.RecordAs(ctx, doer, audit_model.TaskAgentConnect, repo, "agent", bot.Name, "workflow", workflowID)
	return agent, nil
}

func Disconnect(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, agent *branchroom_model.TaskAgent) error {
	runs, err := branchroom_model.GetActiveAgentRunsByAgent(ctx, agent.ID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if _, err := stop(ctx, run, branchroom_model.AgentRunCancelled, "disconnected by "+doer.Name); err != nil {
			log.Error("cancel agent run %d: %v", run.ID, err)
		}
	}
	if err := branchroom_model.DeleteTaskAgent(ctx, agent); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.TaskAgentDisconnect, repo, "agent", agentName(ctx, agent))
	return nil
}

// mayStart refuses bots, agent accounts and agent tokens, so an agent never starts another run itself
func mayStart(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (bool, error) {
	if doer == nil || !doer.IsIndividual() {
		return false, nil
	}
	if _, identity, err := branchroom_model.CredentialIdentity(ctx, user_model.GetDoerCredential(doer)); err != nil || identity != nil {
		return false, err
	}
	if isAgent, err := branchroom_model.IsTaskAgentUser(ctx, doer.ID); err != nil || isAgent {
		return false, err
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, err
	}
	return perm.CanWrite(unit.TypeIssues), nil
}

// Start queues one run of the agent for the issue. A run that is still active is left alone.
func Start(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, agent *branchroom_model.TaskAgent) error {
	if issue.IsPull || issue.IsClosed {
		return nil
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return err
	}
	if ok, err := mayStart(ctx, doer, issue.Repo); err != nil || !ok {
		return err
	}
	var run *branchroom_model.AgentRun
	err := globallock.LockAndDo(ctx, lockKey(issue.ID), func(ctx context.Context) error {
		existing, err := branchroom_model.GetAgentRun(ctx, issue.ID, agent.ID)
		if err != nil {
			return err
		}
		if existing != nil && existing.Status.IsActive() {
			return nil
		}
		if existing == nil {
			run = &branchroom_model.AgentRun{RepoID: issue.RepoID, IssueID: issue.ID, AgentID: agent.ID, Status: branchroom_model.AgentRunQueued, Attempt: 1, TriggerUserID: doer.ID}
			return insertRun(ctx, run)
		}
		run = existing
		run.Status, run.Attempt, run.TriggerUserID, run.ActionRunID, run.TokenID, run.Message = branchroom_model.AgentRunQueued, run.Attempt+1, doer.ID, 0, 0, ""
		_, err = branchroom_model.UpdateAgentRun(ctx, run, nil, "status", "attempt", "trigger_user_id", "action_run_id", "token_id", "message")
		return err
	})
	if err != nil || run == nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.TaskAgentStart, issue.Repo, "agent", agentName(ctx, agent), "issue", issue.Index)
	dispatch(ctx, doer, issue, agent, run)
	return nil
}

func insertRun(ctx context.Context, run *branchroom_model.AgentRun) error {
	return db.Insert(ctx, run)
}

// dispatch passes only numbers to the workflow, issue text never becomes a workflow input
func dispatch(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, agent *branchroom_model.TaskAgent, run *branchroom_model.AgentRun) {
	runID, err := dispatchWorkflow(ctx, doer, issue, agent, run)
	// someone may cancel while the workflow starts, that decision stands
	active := []branchroom_model.AgentRunStatus{branchroom_model.AgentRunQueued, branchroom_model.AgentRunWorking, branchroom_model.AgentRunNeedsInput}
	if err != nil {
		run.Status, run.Message = branchroom_model.AgentRunFailed, truncate("could not start the workflow: "+err.Error())
		_, err = branchroom_model.UpdateAgentRun(ctx, run, active, "status", "message")
	} else {
		run.ActionRunID = runID
		var stored bool
		stored, err = branchroom_model.UpdateAgentRun(ctx, run, active, "action_run_id")
		if err == nil && !stored {
			err = cancelActionRun(ctx, run)
		} else if err == nil {
			err = settleFinished(ctx, run)
		}
	}
	if err != nil {
		log.Error("agent run %d: %v", run.ID, err)
	}
}

// settleFinished catches a workflow that was over before its number was stored, like one whose only job is skipped
func settleFinished(ctx context.Context, run *branchroom_model.AgentRun) error {
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, run.ActionRunID)
	if err == nil {
		settle(ctx, actionRun)
	}
	return err
}

func dispatchWorkflow(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, agent *branchroom_model.TaskAgent, run *branchroom_model.AgentRun) (int64, error) {
	repo := issue.Repo
	if !repo.UnitEnabled(ctx, unit.TypeActions) {
		return 0, util.NewInvalidArgumentErrorf("Actions are disabled in this repository")
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return 0, err
	}
	defer gitRepo.Close()
	ref := agent.Ref
	if ref == "" {
		ref = repo.DefaultBranch
	}
	reqCtx := reqctx.FromContext(ctx)
	if reqCtx == nil {
		var finished func()
		var c context.Context
		c, finished = reqctx.NewRequestContext(ctx, "task agent dispatch")
		defer finished()
		reqCtx = reqctx.FromContext(c)
	}
	return actions_service.DispatchActionWorkflow(reqCtx, doer, repo, gitRepo, agent.WorkflowID, ref, 0, func(wd *model.WorkflowDispatch, inputs map[string]any) error {
		for name, cfg := range wd.Inputs {
			inputs[name] = cfg.Default
		}
		inputs["issue"] = strconv.FormatInt(issue.Index, 10)
		inputs["agent_run"] = strconv.FormatInt(run.ID, 10)
		return nil
	})
}

func truncate(s string) string {
	if r := []rune(s); len(r) > 255 {
		return string(r[:255])
	}
	return s
}

// stop ends an active run, revokes its token and cancels its workflow run
func stop(ctx context.Context, run *branchroom_model.AgentRun, status branchroom_model.AgentRunStatus, message string) (bool, error) {
	run.Status, run.Message = status, truncate(message)
	ok, err := branchroom_model.UpdateAgentRun(ctx, run, []branchroom_model.AgentRunStatus{branchroom_model.AgentRunQueued, branchroom_model.AgentRunWorking, branchroom_model.AgentRunNeedsInput}, "status", "message")
	if err != nil || !ok {
		return ok, err
	}
	// each step stands on its own, a token that can't be revoked is one more reason to stop the workflow
	revokeErr := branchroom_model.RevokeAgentRunToken(ctx, run)
	if status != branchroom_model.AgentRunCancelled {
		return true, revokeErr
	}
	return true, errors.Join(revokeErr, cancelStoredActionRun(ctx, run))
}

func cancelStoredActionRun(ctx context.Context, run *branchroom_model.AgentRun) error {
	// the workflow may have been stored after the caller loaded the run
	current, err := branchroom_model.GetAgentRunByID(ctx, run.ID)
	if err != nil || current.Attempt != run.Attempt || current.ActionRunID == 0 {
		return err
	}
	run.ActionRunID = current.ActionRunID
	return cancelActionRun(ctx, run)
}

func cancelActionRun(ctx context.Context, run *branchroom_model.AgentRun) error {
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, run.ActionRunID)
	if errors.Is(err, util.ErrNotExist) {
		return nil // somebody deleted the finished workflow run
	} else if err != nil || actionRun.Status.IsDone() {
		return err
	}
	jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, actionRun)
	if err != nil {
		return err
	}
	_, err = actions_service.CancelRun(ctx, actionRun, jobs)
	return err
}

// Cancel stops an active run for a person with write access
func Cancel(ctx context.Context, run *branchroom_model.AgentRun, doer *user_model.User) error {
	ok, err := stop(ctx, run, branchroom_model.AgentRunCancelled, "cancelled by "+doer.Name)
	if err == nil && !ok {
		return util.NewInvalidArgumentErrorf("the agent is not running")
	}
	if ok {
		recordStop(ctx, run, doer)
	}
	return err
}

func recordStop(ctx context.Context, run *branchroom_model.AgentRun, doer *user_model.User) {
	issue, err := issues_model.GetIssueByID(ctx, run.IssueID)
	if err == nil {
		err = issue.LoadRepo(ctx)
	}
	if err != nil {
		log.Error("recordStop agent run %d: %v", run.ID, err)
		return
	}
	name := "agent"
	if agent, err := branchroom_model.GetTaskAgentByID(ctx, run.RepoID, run.AgentID); err == nil {
		name = agentName(ctx, agent)
	}
	audit.RecordAs(ctx, doer, audit_model.TaskAgentStop, issue.Repo, "agent", name, "issue", issue.Index)
}

// Retry starts a finished run, or one waiting for input, again while the agent is still assigned
func Retry(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, run *branchroom_model.AgentRun) error {
	if run.Status.IsActive() && run.Status != branchroom_model.AgentRunNeedsInput {
		return util.NewInvalidArgumentErrorf("the agent is still running")
	}
	if issue.IsClosed {
		return util.NewInvalidArgumentErrorf("reopen the issue first")
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return err
	}
	agent, err := branchroom_model.GetTaskAgentByID(ctx, issue.RepoID, run.AgentID)
	if err != nil {
		return err
	}
	if assigned, err := issues_model.IsUserAssignedToIssue(ctx, issue, agent.UserID); err != nil {
		return err
	} else if !assigned {
		return util.NewInvalidArgumentErrorf("assign the agent to the issue first")
	}
	if ok, err := mayStart(ctx, doer, issue.Repo); err != nil {
		return err
	} else if !ok {
		return util.NewPermissionDeniedErrorf("only people with write access can start an agent")
	}
	if run.Status == branchroom_model.AgentRunNeedsInput {
		if _, err := stop(ctx, run, branchroom_model.AgentRunCancelled, "retried by "+doer.Name); err != nil {
			return err
		}
	}
	return Start(ctx, doer, issue, agent)
}

// Report records what the agent says about its own run. Finishing revokes its token.
func Report(ctx context.Context, run *branchroom_model.AgentRun, status branchroom_model.AgentRunStatus, message string) error {
	if !branchroom_model.ValidAgentReport(status) {
		return util.NewInvalidArgumentErrorf("invalid status %q", status)
	}
	if status == branchroom_model.AgentRunDone || status == branchroom_model.AgentRunFailed {
		ok, err := stop(ctx, run, status, message)
		if err == nil && !ok {
			return util.NewInvalidArgumentErrorf("the run has already finished")
		}
		return err
	}
	run.Status, run.Message = status, truncate(message)
	ok, err := branchroom_model.UpdateAgentRun(ctx, run, []branchroom_model.AgentRunStatus{branchroom_model.AgentRunWorking, branchroom_model.AgentRunNeedsInput}, "status", "message")
	if err == nil && !ok {
		return util.NewInvalidArgumentErrorf("the run is not active")
	}
	return err
}

// ClaimToken gives the workflow run that was started for the agent run its agent token, once
func ClaimToken(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, run *branchroom_model.AgentRun) (*api.AgentRunToken, error) {
	taskID, isJob := user_model.GetActionsUserTaskID(doer)
	if !isJob {
		return nil, util.NewPermissionDeniedErrorf("only the agent's workflow run can claim its token")
	}
	task, err := actions_model.GetTaskByID(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if err := task.LoadJob(ctx); err != nil {
		return nil, err
	}
	if task.RepoID != run.RepoID || run.ActionRunID == 0 || task.Job.RunID != run.ActionRunID {
		return nil, util.NewPermissionDeniedErrorf("only the agent's workflow run can claim its token")
	}
	if !run.Status.IsActive() {
		return nil, util.NewAlreadyExistErrorf("this agent run has ended, choose Retry on the issue to start a new one")
	}
	if run.Status != branchroom_model.AgentRunQueued || run.TokenID != 0 {
		return nil, util.NewAlreadyExistErrorf("the token was already claimed")
	}
	agent, err := branchroom_model.GetTaskAgentByID(ctx, run.RepoID, run.AgentID)
	if err != nil {
		return nil, err
	}
	trigger, err := user_model.GetUserByID(ctx, run.TriggerUserID)
	if err != nil {
		return nil, err
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return nil, err
	}
	expires := timeutil.TimeStampNow().AddDuration(tokenLifetime)
	if limit := setting.Security.MaxTokenDuration; limit > 0 && limit < tokenLifetime {
		expires = timeutil.TimeStampNow().AddDuration(limit)
	}
	token := &auth_model.AccessToken{
		UID:           agent.UserID,
		Name:          fmt.Sprintf("agent run %d attempt %d", run.ID, run.Attempt),
		Scope:         auth_model.AccessTokenScopeWriteIssue + "," + auth_model.AccessTokenScopeWriteRepository + "," + auth_model.AccessTokenScopeReadUser, // clients ask who they are first
		ExpiresUnix:   expires,
		RepositoryIDs: []int64{run.RepoID},
		AgentIdentity: &api.AgentIdentity{Agent: agentName(ctx, agent), TaskURL: issue.HTMLURL(ctx), Sponsor: trigger.Name},
	}
	if err := auth_model.NewAccessToken(ctx, token); err != nil {
		return nil, err
	}
	run.TokenID, run.Status = token.ID, branchroom_model.AgentRunWorking
	ok, err := branchroom_model.UpdateAgentRun(ctx, run, []branchroom_model.AgentRunStatus{branchroom_model.AgentRunQueued}, "token_id", "status")
	if err == nil && !ok {
		err = util.NewAlreadyExistErrorf("the token was already claimed")
	}
	if err != nil {
		if delErr := auth_model.DeleteAccessTokenByID(ctx, token.ID, agent.UserID); delErr != nil {
			log.Error("delete unclaimed agent token %d: %v", token.ID, delErr)
		}
		return nil, err
	}
	return &api.AgentRunToken{Token: token.Token, ExpiresAt: expires.AsTime()}, nil
}

func agentName(ctx context.Context, agent *branchroom_model.TaskAgent) string {
	if u, err := user_model.GetUserByID(ctx, agent.UserID); err == nil {
		return u.DisplayName()
	}
	return "agent"
}
