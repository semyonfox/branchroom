// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
	issue_service "gitea.dev/services/issue"
	"gitea.dev/services/notifications"
	pull_service "gitea.dev/services/pull"

	"xorm.io/builder"
)

func stateIDs(userID int64, state string) *builder.Builder {
	cond := builder.Or(builder.Eq{"state": "done"}.And(builder.Expr("user_inbox_state.updated_unix >= issue.updated_unix")), builder.Eq{"state": "snoozed"}.And(builder.Gt{"snoozed_until": time.Now().Unix()}))
	if state != "" {
		cond = cond.And(builder.Eq{"state": state})
	}
	return builder.Select("issue_id").From("user_inbox_state").Where(builder.Eq{"user_id": userID}.And(cond))
}

// a commit status leaves issue.updated_unix alone, so a check that fails after "done" has to be looked for.
// This only narrows it to the repository, failedSince looks at the pull request's own checks
const repoFailedSinceDone = "EXISTS (SELECT 1 FROM user_inbox_state INNER JOIN commit_status ON commit_status.repo_id = issue.repo_id AND commit_status.updated_unix >= user_inbox_state.updated_unix WHERE user_inbox_state.user_id = ? AND user_inbox_state.issue_id = issue.id AND commit_status.state IN ('failure', 'error'))"

func loadDoneAt(ctx context.Context, userID int64, issues issues_model.IssueList) (map[int64]timeutil.TimeStamp, error) {
	ids := make([]int64, 0, len(issues))
	updated := make(map[int64]timeutil.TimeStamp, len(issues))
	for _, issue := range issues {
		ids = append(ids, issue.ID)
		updated[issue.ID] = issue.UpdatedUnix
	}
	var states []*issues_model.UserInboxState
	if err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID, "state": "done"}).In("issue_id", ids).Find(&states); err != nil {
		return nil, fmt.Errorf("loadDoneAt: %w", err)
	}
	doneAt := make(map[int64]timeutil.TimeStamp, len(states))
	for _, state := range states {
		if at := timeutil.TimeStamp(state.UpdatedUnix); at >= updated[state.IssueID] {
			doneAt[state.IssueID] = at
		}
	}
	return doneAt, nil
}

func failedSince(r *pull_service.Readiness, at timeutil.TimeStamp) bool {
	return r != nil && slices.ContainsFunc(r.Statuses, func(s *git_model.CommitStatus) bool {
		return (s.State.IsFailure() || s.State.IsError()) && s.UpdatedUnix >= at
	})
}

func activeState(userID int64, state string) builder.Cond {
	return builder.In("issue.id", stateIDs(userID, state))
}

func Apply(ctx context.Context, locale translation.Locale, doer *user_model.User, opts api.InboxStateOptions) []api.InboxStateResult {
	results := make([]api.InboxStateResult, 0, len(opts.Items))
	for _, id := range opts.Items {
		result := api.InboxStateResult{ID: id}
		if err := applyItem(ctx, doer, id, opts); err != nil {
			result.Error = resultError(locale, err)
		}
		results = append(results, result)
	}
	_ = cache.GetCache().Delete(needsCountKey(doer.ID))
	return results
}

func userError(key, message string) error {
	return util.ErrorWrapTranslatable(util.NewInvalidArgumentErrorf("%s", message), "inbox.error."+key)
}

func resultError(locale translation.Locale, err error) string {
	if msg, _ := util.ErrorUnwrapForUser(err, locale); msg != "" {
		return msg
	}
	if issues_model.IsErrDependenciesLeft(err) {
		return locale.TrString("repo.issues.dependency.issue_close_blocked")
	}
	log.Error("resultError: %v", err)
	return locale.TrString("inbox.error.failed")
}

func applyItem(ctx context.Context, doer *user_model.User, id int64, opts api.InboxStateOptions) error {
	issue, err := issues_model.GetIssueByID(ctx, id)
	if err != nil {
		return userError("unavailable", "item unavailable")
	}
	if err = issue.LoadRepo(ctx); err != nil {
		return err
	}
	permission, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, doer)
	if err != nil {
		return err
	}
	if !permission.CanReadIssuesOrPulls(issue.IsPull) {
		return userError("unavailable", "item unavailable")
	}
	switch opts.Action {
	case "done", "snooze-day", "snooze-week":
		state := &issues_model.UserInboxState{UserID: doer.ID, IssueID: id, State: "done", UpdatedUnix: time.Now().Unix()}
		if opts.Action != "done" {
			state.State = "snoozed"
			duration := 24 * time.Hour
			if opts.Action == "snooze-week" {
				duration *= 7
			}
			state.SnoozedUntil = time.Now().Add(duration).Unix()
		}
		err := db.WithTx(ctx, func(ctx context.Context) error {
			if _, err := db.GetEngine(ctx).Where("user_id = ? AND issue_id = ?", doer.ID, id).Delete(new(issues_model.UserInboxState)); err != nil {
				return err
			}
			return db.Insert(ctx, state)
		})
		if err != nil || opts.Action != "done" {
			return err
		}
		return notifications.SetIssueReadBy(ctx, id, doer.ID)
	case "assign":
		if issue.Repo.IsArchived {
			return userError("archived", "repository is archived")
		}
		if !permission.CanWriteIssuesOrPulls(issue.IsPull) {
			return userError("assign", "cannot assign this item")
		}
		return issue_service.AddAssignees(ctx, issue, doer, []int64{doer.ID})
	case "close":
		if issue.Repo.IsArchived {
			return userError("archived", "repository is archived")
		}
		if !permission.CanWriteIssuesOrPulls(issue.IsPull) && issue.PosterID != doer.ID {
			return userError("close", "cannot close this item")
		}
		if issue.IsClosed {
			return userError("already_closed", "item is already closed")
		}
		switch opts.Reason {
		case "duplicate", "not planned", "out of scope":
		case "needs a rebase":
			if !issue.IsPull {
				return userError("rebase", "only pull requests can need a rebase")
			}
		default:
			return userError("close_reason", "choose a close reason")
		}
		return issue_service.CloseIssueWithComment(ctx, issue, doer, "Close reason: "+opts.Reason+".")
	case "priority":
		if issue.Repo.IsArchived {
			return userError("archived", "repository is archived")
		}
		if !permission.CanWriteIssuesOrPulls(issue.IsPull) {
			return userError("priority", "cannot change priority on this item")
		}
		if opts.Priority == nil || !issues_model.ValidPriority(*opts.Priority) {
			return userError("invalid_priority", "invalid priority")
		}
		return issue_service.ChangePriority(ctx, issue, doer, *opts.Priority)
	default:
		return userError("unknown_action", "unknown inbox action")
	}
}
