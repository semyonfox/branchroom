// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package preview runs one before and after pair per pull request. The repository's own workflows do the work
// on a runner, this package decides when they run and keeps the addresses they report.
package preview

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"gitea.dev/actionslib/pkg/model"
	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/reqctx"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
)

const (
	maxStopTries = 5
	maxURLLength = 2048
)

// reasons a preview is stopped or was not started, each has a translation in repo.pulls.preview.reason
const (
	ReasonManual   = "manual"
	ReasonClosed   = "closed"
	ReasonOutdated = "outdated"
	ReasonExpired  = "expired"
	ReasonLimit    = "limit"
	ReasonFork     = "fork"
	ReasonError    = "error"
)

var (
	ErrLimit        = util.ErrorWrapTranslatable(util.NewInvalidArgumentErrorf("too many previews are up in this repository"), "repo.pulls.preview.reason.limit")
	ErrHeadMoved    = util.ErrorWrapTranslatable(util.NewInvalidArgumentErrorf("the pull request changed since the page was opened"), "repo.pulls.preview.head_moved")
	ErrNotStartable = util.ErrorWrapTranslatable(util.NewInvalidArgumentErrorf("the preview can't be started now"), "repo.pulls.preview.not_startable")
)

func lockRepo(ctx context.Context, repoID int64, f func(context.Context) error) error {
	return globallock.LockAndDo(ctx, fmt.Sprintf("branchroom_preview_%d", repoID), f)
}

func findWorkflow(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, name string) (string, error) {
	if repo.IsEmpty || !repo.UnitEnabled(ctx, unit.TypeActions) {
		return "", util.ErrNotExist
	}
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return "", err
	}
	_, entries, err := actions_module.ListWorkflows(ctx, gitRepo, commit)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() == name+".yml" || entry.Name() == name+".yaml" {
			return entry.Name(), nil
		}
	}
	return "", util.NewNotExistErrorf("the default branch has no %s workflow", name)
}

// IsConfigured tells whether the default branch has both preview workflows
func IsConfigured(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository) (bool, error) {
	for _, name := range []string{actions_model.PreviewStartWorkflow, actions_model.PreviewStopWorkflow} {
		if _, err := findWorkflow(ctx, repo, gitRepo, name); errors.Is(err, util.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
	}
	return true, nil
}

// dispatch always takes the workflow from the default branch, a pull request can't change what a preview does with secrets
func dispatch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, name string, p *actions_model.Preview, pull int64) (int64, error) {
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return 0, err
	}
	defer gitRepo.Close()
	workflowID, err := findWorkflow(ctx, repo, gitRepo, name)
	if err != nil {
		return 0, err
	}
	reqCtx := reqctx.FromContext(ctx)
	if reqCtx == nil {
		c, finished := reqctx.NewRequestContext(ctx, "preview dispatch")
		defer finished()
		reqCtx = reqctx.FromContext(c)
	}
	return actions_service.DispatchActionWorkflow(reqCtx, doer, repo, gitRepo, workflowID, repo.DefaultBranch, 0, func(wd *model.WorkflowDispatch, inputs map[string]any) error {
		for name, cfg := range wd.Inputs {
			inputs[name] = cfg.Default
		}
		inputs["preview_id"] = strconv.FormatInt(p.ID, 10)
		inputs["pull_request"] = strconv.FormatInt(pull, 10)
		inputs["base_sha"] = p.BaseSHA
		inputs["head_sha"] = p.HeadSHA
		return nil
	})
}

// Start opens the pair for the head the doer was looking at, the caller has checked that they may run workflows
func Start(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, expectedHead string) error {
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	return lockRepo(ctx, pr.BaseRepoID, func(ctx context.Context) error {
		head, err := git.GetFullCommitID(ctx, pr.BaseRepo, pr.GetGitHeadRefName())
		if err != nil {
			return err
		}
		if expectedHead != head {
			return ErrHeadMoved
		}
		base, err := git.GetFullCommitID(ctx, pr.BaseRepo, git.BranchPrefix+pr.BaseBranch)
		if err != nil {
			return err
		}
		old, err := actions_model.GetPreviewByPullID(ctx, pr.ID)
		if err != nil {
			return err
		}
		if pr.HasMerged || pr.Issue.IsClosed || (old != nil && old.State != actions_model.PreviewStopped && old.State != actions_model.PreviewFailed) {
			return ErrNotStartable
		}
		up, err := actions_model.CountOccupyingPreviews(ctx, pr.BaseRepoID, pr.ID)
		if err != nil {
			return err
		}
		if up >= setting.Actions.PreviewLimit {
			return ErrLimit
		}

		p := &actions_model.Preview{RepoID: pr.BaseRepoID, PullID: pr.ID, State: actions_model.PreviewStarting, BaseSHA: base, HeadSHA: head, RequesterID: doer.ID}
		p.ExpiresUnix = timeutil.TimeStampNow().AddDuration(setting.Actions.PreviewLifetime)
		if old != nil {
			p.ID, p.CreatedUnix = old.ID, old.CreatedUnix
		}
		if err := actions_model.SavePreview(ctx, p); err != nil {
			return err
		}
		if p.StartRunID, err = dispatch(ctx, doer, pr.BaseRepo, actions_model.PreviewStartWorkflow, p, pr.Index); err != nil {
			if old != nil {
				return errors.Join(err, actions_model.SavePreview(ctx, old))
			}
			return errors.Join(err, actions_model.DeletePreview(ctx, p.ID))
		}
		return actions_model.SavePreview(ctx, p)
	})
}

// StartByLabel is Start for people who can't be shown an error, so the pull request keeps the reason
func StartByLabel(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) error {
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	permission, err := access_model.GetDoerRepoPermission(ctx, pr.BaseRepo, doer)
	if err != nil || !permission.CanWrite(unit.TypeActions) {
		return err
	}
	gitRepo, err := git.OpenRepository(ctx, pr.BaseRepo)
	if err != nil {
		return err
	}
	defer gitRepo.Close()
	if configured, err := IsConfigured(ctx, pr.BaseRepo, gitRepo); err != nil || !configured {
		return err
	}
	if pr.IsFromFork() || pr.IsAgitFlow() {
		// a label doesn't say which commit was looked at, and this one runs a stranger's code
		return refuse(ctx, doer, pr, ReasonFork)
	}
	head, err := git.GetFullCommitID(ctx, pr.BaseRepo, pr.GetGitHeadRefName())
	if err != nil {
		return err
	}
	err = Start(ctx, doer, pr, head)
	switch {
	case err == nil, errors.Is(err, ErrNotStartable):
		return nil
	case errors.Is(err, ErrLimit):
		return refuse(ctx, doer, pr, ReasonLimit)
	default:
		return errors.Join(err, refuse(ctx, doer, pr, ReasonError))
	}
}

func refuse(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, reason string) error {
	return lockRepo(ctx, pr.BaseRepoID, func(ctx context.Context) error {
		p, err := actions_model.GetPreviewByPullID(ctx, pr.ID)
		if err != nil {
			return err
		}
		if p == nil {
			p = &actions_model.Preview{RepoID: pr.BaseRepoID, PullID: pr.ID}
		} else if p.State != actions_model.PreviewStopped {
			return nil
		}
		p.State, p.Reason, p.RequesterID = actions_model.PreviewStopped, reason, doer.ID
		return actions_model.SavePreview(ctx, p)
	})
}

// Stop also tries again when the host could not be cleaned up before
func Stop(ctx context.Context, pr *issues_model.PullRequest) error {
	return lockRepo(ctx, pr.BaseRepoID, func(ctx context.Context) error {
		p, err := actions_model.GetPreviewByPullID(ctx, pr.ID)
		if err != nil || p == nil {
			return err
		}
		if p.IsUp() {
			return beginStop(ctx, p, ReasonManual)
		}
		if p.State == actions_model.PreviewStopFailed {
			p.StopTries = 0
			return dispatchStop(ctx, p)
		}
		return nil
	})
}

func beginStop(ctx context.Context, p *actions_model.Preview, reason string) error {
	// a start that is still running would bring the pair back after the stop
	if run, err := actions_model.GetRunByRepoAndID(ctx, p.RepoID, p.StartRunID); err != nil && !errors.Is(err, util.ErrNotExist) {
		return err
	} else if err == nil && !run.Status.IsDone() {
		jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, run)
		if err != nil {
			return err
		}
		if _, err := actions_service.CancelRun(ctx, run, jobs); err != nil {
			return err
		}
	}
	p.Reason, p.StopTries = reason, 0
	p.BeforeURL, p.AfterURL, p.LoginURL = "", "", ""
	return dispatchStop(ctx, p)
}

// dispatchStop leaves a failed dispatch to the next try, the pair stays listed until a stop run succeeded
func dispatchStop(ctx context.Context, p *actions_model.Preview) error {
	p.State, p.StopRunID = actions_model.PreviewStopping, 0
	p.StopTries++
	p.NextStopUnix = timeutil.TimeStampNow().AddDuration(time.Minute << p.StopTries)
	runID, err := dispatchStopRun(ctx, p)
	if err != nil {
		log.Error("stop preview %d: %v", p.ID, err)
	}
	p.StopRunID = runID
	return actions_model.SavePreview(ctx, p)
}

func dispatchStopRun(ctx context.Context, p *actions_model.Preview) (int64, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, p.RepoID)
	if err != nil {
		return 0, err
	}
	_, requester, err := user_model.GetPossibleUserByID(ctx, p.RequesterID)
	if err != nil {
		return 0, err
	}
	var index int64
	if pr, err := issues_model.GetPullRequestByID(ctx, p.PullID); err == nil {
		index = pr.Index
	} else if !errors.Is(err, util.ErrNotExist) {
		return 0, err
	}
	return dispatch(ctx, requester, repo, actions_model.PreviewStopWorkflow, p, index)
}

// stopReason is empty while the pair should stay up
func stopReason(ctx context.Context, p *actions_model.Preview) (string, error) {
	pr, err := issues_model.GetPullRequestByID(ctx, p.PullID)
	if errors.Is(err, util.ErrNotExist) {
		return ReasonClosed, nil
	} else if err != nil {
		return "", err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return "", err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return "", err
	}
	if pr.HasMerged || pr.Issue.IsClosed {
		return ReasonClosed, nil
	}
	if p.ExpiresUnix <= timeutil.TimeStampNow() {
		return ReasonExpired, nil
	}
	head, err := git.GetFullCommitID(ctx, pr.BaseRepo, pr.GetGitHeadRefName())
	if err != nil {
		return "", err
	}
	if head != p.HeadSHA {
		return ReasonOutdated, nil
	}
	return "", nil
}

// runResult reports a run that is gone as finished without success
func runResult(ctx context.Context, repoID, runID int64) (done, success bool, err error) {
	run, err := actions_model.GetRunByRepoAndID(ctx, repoID, runID)
	if errors.Is(err, util.ErrNotExist) {
		return true, false, nil
	} else if err != nil {
		return false, false, err
	}
	return run.Status.IsDone(), run.Status.IsSuccess(), nil
}

// Refresh moves a preview on after its pull request, its runs or the clock changed
func Refresh(ctx context.Context, repoID, id int64) error {
	return lockRepo(ctx, repoID, func(ctx context.Context) error {
		p, err := actions_model.GetPreviewByRepoAndID(ctx, repoID, id)
		if errors.Is(err, util.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if p.IsUp() {
			reason, err := stopReason(ctx, p)
			if err != nil {
				return err
			}
			if reason != "" {
				return beginStop(ctx, p, reason)
			}
			if p.State != actions_model.PreviewStarting {
				return nil
			}
			if done, _, err := runResult(ctx, repoID, p.StartRunID); err != nil || !done {
				return err
			}
			p.State = actions_model.PreviewFailed // it would be ready if it had reported its addresses
			return actions_model.SavePreview(ctx, p)
		}
		if p.State != actions_model.PreviewStopping {
			return nil
		}
		done, success, err := runResult(ctx, repoID, p.StopRunID)
		if err != nil || !done {
			return err
		}
		switch {
		case success:
			if exists, err := db.ExistByID[issues_model.PullRequest](ctx, p.PullID); err != nil {
				return err
			} else if !exists {
				return actions_model.DeletePreview(ctx, p.ID)
			}
			p.State = actions_model.PreviewStopped
			return actions_model.SavePreview(ctx, p)
		case p.StopTries >= maxStopTries:
			p.State = actions_model.PreviewStopFailed
			return actions_model.SavePreview(ctx, p)
		case p.NextStopUnix <= timeutil.TimeStampNow():
			return dispatchStop(ctx, p)
		}
		return nil
	})
}

// RefreshAll catches expiry, finished runs and events lost in a restart
func RefreshAll(ctx context.Context) error {
	previews, err := actions_model.FindUnsettledPreviews(ctx)
	if err != nil {
		return err
	}
	for _, p := range previews {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := Refresh(ctx, p.RepoID, p.ID); err != nil {
			log.Error("refresh preview %d: %v", p.ID, err)
		}
	}
	return nil
}

func checkURL(name, value string, required bool) error {
	if value == "" && !required {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || len(value) > maxURLLength || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return util.NewInvalidArgumentErrorf("%s must be an http or https address", name)
	}
	return nil
}

// Report saves the addresses of a pair. Only a job of its own start run may do that.
func Report(ctx context.Context, taskID, repoID, id int64, beforeURL, afterURL, loginURL string) error {
	return lockRepo(ctx, repoID, func(ctx context.Context) error {
		p, err := actions_model.GetPreviewByRepoAndID(ctx, repoID, id)
		if err != nil {
			return err
		}
		task, err := actions_model.GetTaskByID(ctx, taskID)
		if err != nil {
			return err
		}
		if err := task.LoadJob(ctx); err != nil {
			return err
		}
		if task.RepoID != repoID || task.Job.RunID != p.StartRunID || !p.IsUp() {
			return util.NewNotExistErrorf("preview %d does not exist", id)
		}
		if err := errors.Join(checkURL("before_url", beforeURL, true), checkURL("after_url", afterURL, true), checkURL("login_url", loginURL, false)); err != nil {
			return err
		}
		if loginURL != "" {
			if loginURL, err = secret.EncryptSecret(setting.SecretKey, loginURL); err != nil {
				return err
			}
		}
		p.State, p.BeforeURL, p.AfterURL, p.LoginURL = actions_model.PreviewReady, beforeURL, afterURL, loginURL
		return actions_model.SavePreview(ctx, p)
	})
}

// LoginURL is only for signed-in people, never for agents or the API
func LoginURL(p *actions_model.Preview) (string, error) {
	if p.LoginURL == "" {
		return "", nil
	}
	return secret.DecryptSecret(setting.SecretKey, p.LoginURL)
}
