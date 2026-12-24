// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/util"
	commitstatus_service "gitea.dev/services/repository/commitstatus"

	"github.com/google/go-github/v93/github"
)

// checkPrefix keeps a result from GitHub apart from one of this site, also in the list of required checks
const checkPrefix = "GitHub: "

const checksUnreadable = "GitHub check runs"

type mappedPull struct {
	PullID   int64
	RemoteID int64
}

// importChecks reads what does not move a pull request's updated_at on GitHub: check results, and whether GitHub would merge it
func (im *importer) importChecks(ctx context.Context) error {
	var pulls []*mappedPull
	if err := db.GetEngine(ctx).Table("pull_request").Select("pull_request.id AS pull_id, item.remote_id AS remote_id").
		Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Join("INNER", []string{"branchroom_github_sync_item", "item"}, "item.local_id = issue.id AND item.repo_id = issue.repo_id AND item.kind = ? AND item.remote_id <> 0", repo_model.GitHubItemIssue).
		Where("issue.repo_id = ? AND issue.is_closed = ? AND pull_request.has_merged = ?", im.repo.ID, false, false).
		OrderBy("pull_request.id").Find(&pulls); err != nil {
		return err
	}
	readable := true
	for _, p := range pulls {
		pr, err := issues_model.GetPullRequestByID(ctx, p.PullID)
		if err != nil {
			return err
		}
		pull, err := im.getPull(ctx, int(p.RemoteID))
		if err == nil {
			err = im.applyPull(ctx, pr, pull)
		}
		if err == nil {
			readable, err = im.importResults(ctx, pull.GetHead().GetSHA(), readable)
		}
		if errors.Is(err, errNotArrived) || errors.Is(err, errRefMoved) {
			continue // pushed while this ran, the next sync has it
		}
		if err != nil {
			if isFatal(err) {
				return err
			}
			im.problem("GitHub #%d: %v", p.RemoteID, err)
		}
	}
	if !readable {
		im.problem("The token can not read check runs on GitHub, a classic token with the repo scope can")
	}
	return nil
}

// importResults keeps the results of one commit as commit statuses here, and reports whether check runs can be read
func (im *importer) importResults(ctx context.Context, sha string, readable bool) (bool, error) {
	latest, err := git_model.GetLatestCommitStatus(ctx, im.repo.ID, sha, db.ListOptionsAll)
	if err != nil {
		return readable, err
	}
	known := make(map[string]*git_model.CommitStatus, len(latest))
	for _, status := range latest {
		known[status.ContextHash] = status
	}
	store := func(name, source string, state commitstatus.CommitStatusState, link, description string) error {
		status := &git_model.CommitStatus{
			State: state, TargetURL: link, Description: util.TruncateRunes(description, 255), Context: checkPrefix + name,
			// two apps may report the same name
			ContextHash: git_model.HashCommitStatusContext("github " + source + " " + name),
		}
		if old := known[status.ContextHash]; old != nil && old.State == status.State && old.TargetURL == status.TargetURL && old.Description == status.Description {
			return nil
		}
		return commitstatus_service.CreateCommitStatus(ctx, im.repo, user_model.NewGhostUser(), sha, status)
	}

	statusOpts := &github.ListOptions{PerPage: perPage}
	for {
		combined, resp, err := im.client.Repositories.GetCombinedStatus(ctx, im.s.Owner, im.s.Name, sha, statusOpts)
		if err != nil {
			return readable, classify(err)
		}
		for _, st := range combined.Statuses {
			if st.GetContext() == BatchContext {
				continue // this side's own result
			}
			state := commitstatus.CommitStatusState(st.GetState())
			if !state.IsPending() && !state.IsSuccess() && !state.IsError() && !state.IsFailure() {
				state = commitstatus.CommitStatusError
			}
			if err := store(st.GetContext(), "status", state, st.GetTargetURL(), st.GetDescription()); err != nil {
				return readable, err
			}
		}
		if resp.NextPage == 0 {
			break
		}
		statusOpts.Page = resp.NextPage
	}

	unreadable := known[git_model.HashCommitStatusContext("github sync "+checksUnreadable)]
	runOpts := &github.ListCheckRunsOptions{ListOptions: github.ListOptions{PerPage: 30}} // a longer page is too large for the answer cache
	for readable {
		runs, resp, err := im.client.Checks.ListCheckRunsForRef(ctx, im.s.Owner, im.s.Name, sha, runOpts)
		if refused, ok := errors.AsType[*github.ErrorResponse](err); ok && refused.Response != nil &&
			(refused.Response.StatusCode == http.StatusForbidden || refused.Response.StatusCode == http.StatusNotFound) {
			readable = false
			break
		}
		if err != nil {
			return readable, classify(err)
		}
		for _, run := range runs.CheckRuns {
			link := run.GetDetailsURL()
			if link == "" {
				link = run.GetHTMLURL()
			}
			if err := store(run.GetName(), fmt.Sprintf("app %d", run.GetApp().GetID()), runState(run), link, run.GetOutput().GetTitle()); err != nil {
				return readable, err
			}
		}
		if resp.NextPage == 0 {
			break
		}
		runOpts.Page = resp.NextPage
	}
	if !readable {
		return readable, store(checksUnreadable, "sync", commitstatus.CommitStatusPending, "", "The token can not read check runs")
	}
	if unreadable != nil {
		return readable, store(checksUnreadable, "sync", commitstatus.CommitStatusSkipped, "", "The token can read check runs")
	}
	return readable, nil
}

func runState(run *github.CheckRun) commitstatus.CommitStatusState {
	if run.GetStatus() != "completed" {
		return commitstatus.CommitStatusPending
	}
	switch run.GetConclusion() {
	case "success":
		return commitstatus.CommitStatusSuccess
	case "neutral", "skipped":
		return commitstatus.CommitStatusSkipped
	case "failure", "timed_out", "action_required":
		return commitstatus.CommitStatusFailure
	}
	return commitstatus.CommitStatusError
}
