// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"fmt"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// TaskAgent connects a bot account to a workflow that starts when an issue is assigned to the bot
type TaskAgent struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(repo_user) NOT NULL"`
	UserID      int64              `xorm:"UNIQUE(repo_user) INDEX NOT NULL"`
	WorkflowID  string             `xorm:"VARCHAR(255) NOT NULL"`
	Ref         string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // empty means the default branch
	CreatedByID int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (TaskAgent) TableName() string { return "branchroom_task_agent" }

type AgentRunStatus string

const (
	AgentRunQueued     AgentRunStatus = "queued"
	AgentRunWorking    AgentRunStatus = "working"
	AgentRunNeedsInput AgentRunStatus = "needs_input"
	AgentRunDone       AgentRunStatus = "done"
	AgentRunFailed     AgentRunStatus = "failed"
	AgentRunCancelled  AgentRunStatus = "cancelled"
)

func (s AgentRunStatus) IsActive() bool {
	return s == AgentRunQueued || s == AgentRunWorking || s == AgentRunNeedsInput
}

// AgentReportable lists what an agent may report about its own run
var AgentReportable = []AgentRunStatus{AgentRunWorking, AgentRunNeedsInput, AgentRunDone, AgentRunFailed}

// AgentRun is the one run record of an agent on an issue. A retry or a new assignment reuses it with the next attempt.
type AgentRun struct {
	ID            int64              `xorm:"pk autoincr"`
	RepoID        int64              `xorm:"INDEX NOT NULL"`
	IssueID       int64              `xorm:"UNIQUE(issue_agent) NOT NULL"`
	AgentID       int64              `xorm:"UNIQUE(issue_agent) INDEX NOT NULL"`
	Status        AgentRunStatus     `xorm:"VARCHAR(16) NOT NULL"`
	Attempt       int                `xorm:"NOT NULL DEFAULT 1"`
	TriggerUserID int64              `xorm:"NOT NULL"`
	ActionRunID   int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	TokenID       int64              `xorm:"NOT NULL DEFAULT 0"`
	Message       string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

func (AgentRun) TableName() string { return "branchroom_agent_run" }

func init() {
	db.RegisterModel(new(TaskAgent))
	db.RegisterModel(new(AgentRun))
}

func GetTaskAgents(ctx context.Context, repoID int64) ([]*TaskAgent, error) {
	var agents []*TaskAgent
	err := db.GetEngine(ctx).Where("repo_id = ?", repoID).OrderBy("id").Find(&agents)
	return agents, err
}

func GetTaskAgentByUser(ctx context.Context, repoID, userID int64) (*TaskAgent, error) {
	agent := new(TaskAgent)
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND user_id = ?", repoID, userID).Get(agent)
	if err != nil || !has {
		return nil, err
	}
	return agent, nil
}

func GetTaskAgentByID(ctx context.Context, repoID, id int64) (*TaskAgent, error) {
	agent := new(TaskAgent)
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND id = ?", repoID, id).Get(agent)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, util.NewNotExistErrorf("agent does not exist")
	}
	return agent, nil
}

// IsTaskAgentUser tells whether the account is connected as an agent anywhere, so it never starts agent runs itself
func IsTaskAgentUser(ctx context.Context, userID int64) (bool, error) {
	return db.GetEngine(ctx).Where("user_id = ?", userID).Exist(new(TaskAgent))
}

func CreateTaskAgent(ctx context.Context, agent *TaskAgent) error {
	if exist, err := db.GetEngine(ctx).Where("repo_id = ? AND user_id = ?", agent.RepoID, agent.UserID).Exist(new(TaskAgent)); err != nil {
		return err
	} else if exist {
		return util.NewAlreadyExistErrorf("this account is already connected")
	}
	return db.Insert(ctx, agent)
}

func GetAgentRun(ctx context.Context, issueID, agentID int64) (*AgentRun, error) {
	run := new(AgentRun)
	has, err := db.GetEngine(ctx).Where("issue_id = ? AND agent_id = ?", issueID, agentID).Get(run)
	if err != nil || !has {
		return nil, err
	}
	return run, nil
}

func GetAgentRunByID(ctx context.Context, id int64) (*AgentRun, error) {
	run := new(AgentRun)
	has, err := db.GetEngine(ctx).ID(id).Get(run)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, util.NewNotExistErrorf("agent run does not exist")
	}
	return run, nil
}

func GetAgentRunsByIssue(ctx context.Context, issueID int64) ([]*AgentRun, error) {
	var runs []*AgentRun
	err := db.GetEngine(ctx).Where("issue_id = ?", issueID).OrderBy("id").Find(&runs)
	return runs, err
}

func GetActiveAgentRunsByActionRun(ctx context.Context, actionRunID int64) ([]*AgentRun, error) {
	var runs []*AgentRun
	err := db.GetEngine(ctx).Where("action_run_id = ?", actionRunID).
		In("status", AgentRunQueued, AgentRunWorking, AgentRunNeedsInput).Find(&runs)
	return runs, err
}

func GetActiveAgentRunsByAgent(ctx context.Context, agentID int64) ([]*AgentRun, error) {
	var runs []*AgentRun
	err := db.GetEngine(ctx).Where("agent_id = ?", agentID).
		In("status", AgentRunQueued, AgentRunWorking, AgentRunNeedsInput).Find(&runs)
	return runs, err
}

// UpdateAgentRun writes the columns when the same attempt is still in one of the from states, and reports whether it did
func UpdateAgentRun(ctx context.Context, run *AgentRun, from []AgentRunStatus, cols ...string) (bool, error) {
	sess := db.GetEngine(ctx).ID(run.ID).Cols(append(cols, "updated_unix")...)
	if len(from) > 0 {
		sess = sess.In("status", from).And("attempt = ?", run.Attempt)
	}
	affected, err := sess.Update(run)
	if err != nil {
		return false, fmt.Errorf("UpdateAgentRun: %w", err)
	}
	if affected > 0 || len(from) == 0 {
		return affected > 0, nil
	}
	// MySQL doesn't count a row that already had these values
	return db.GetEngine(ctx).Where("id = ? AND attempt = ?", run.ID, run.Attempt).In("status", from).Exist(new(AgentRun))
}

// RevokeAgentRunToken deletes the run's token so it stops working at once
func RevokeAgentRunToken(ctx context.Context, run *AgentRun) error {
	// the job may have claimed its token after the caller loaded the run
	if _, err := db.GetEngine(ctx).Table(new(AgentRun)).ID(run.ID).Cols("token_id").Get(&run.TokenID); err != nil {
		return err
	}
	if run.TokenID == 0 {
		return nil
	}
	if _, err := db.GetEngine(ctx).Exec("DELETE FROM access_token WHERE id = ?", run.TokenID); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("token_id = ?", run.TokenID).Delete(new(TokenIdentity)); err != nil {
		return err
	}
	run.TokenID = 0
	_, err := db.GetEngine(ctx).ID(run.ID).Cols("token_id").Update(run)
	return err
}

// DeleteAgentRuns removes the runs matching cond together with their tokens
func DeleteAgentRuns(ctx context.Context, cond builder.Cond) error {
	var runs []*AgentRun
	if err := db.GetEngine(ctx).Where(cond).Find(&runs); err != nil {
		return err
	}
	for _, run := range runs {
		if err := RevokeAgentRunToken(ctx, run); err != nil {
			return err
		}
	}
	_, err := db.GetEngine(ctx).Where(cond).Delete(new(AgentRun))
	return err
}

// DeleteTaskAgent disconnects an agent and stops its runs' tokens
func DeleteTaskAgent(ctx context.Context, agent *TaskAgent) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := DeleteAgentRuns(ctx, builder.Eq{"agent_id": agent.ID}); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).ID(agent.ID).Delete(new(TaskAgent))
		return err
	})
}

// DeleteTaskAgentsOfRepo is used when the repository goes away or changes owner
func DeleteTaskAgentsOfRepo(ctx context.Context, repoID int64) error {
	if err := DeleteAgentRuns(ctx, builder.Eq{"repo_id": repoID}); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(TaskAgent))
	return err
}

// DeleteTaskAgentsOfUser is used when the bot account is deleted
func DeleteTaskAgentsOfUser(ctx context.Context, userID int64) error {
	var agents []*TaskAgent
	if err := db.GetEngine(ctx).Where("user_id = ?", userID).Find(&agents); err != nil {
		return err
	}
	for _, a := range agents {
		if err := DeleteTaskAgent(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

func ValidAgentReport(s AgentRunStatus) bool {
	return slices.Contains(AgentReportable, s)
}
