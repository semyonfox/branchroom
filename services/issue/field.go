// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"errors"
	"strconv"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/util"
)

// ErrEditConflict means the value changed since the editor loaded it
var ErrEditConflict = errors.New("changed by someone else")

// EditConflictError carries the value the editor did not see
type EditConflictError struct {
	Name    string
	Current string
}

func (e *EditConflictError) Error() string {
	return e.Name + " was changed by someone else"
}

func (e *EditConflictError) Unwrap() error { return ErrEditConflict }

// EditLockKey serialises compare-and-set edits of one issue
func EditLockKey(issueID int64) string {
	return "issue-edit-" + strconv.FormatInt(issueID, 10)
}

type FieldInput struct {
	Field *issues_model.IssueField
	Value string
	// Expected, when set, is the value the editor saw. The edit fails with EditConflictError if it changed.
	Expected *string
}

// SetIssueFields applies all inputs or none and records each change in the timeline
func SetIssueFields(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, inputs []FieldInput) error {
	if issue.IsPull {
		return util.NewInvalidArgumentErrorf("fields apply to issues only")
	}
	return globallock.LockAndDo(ctx, EditLockKey(issue.ID), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			stored, err := issues_model.GetIssueFieldValues(ctx, []int64{issue.ID})
			if err != nil {
				return err
			}
			if err := issue.LoadRepo(ctx); err != nil {
				return err
			}
			for _, in := range inputs {
				if in.Field.RepoID != issue.RepoID {
					return util.NewInvalidArgumentErrorf("field %s belongs to another repository", in.Field.Name)
				}
				value, err := in.Field.ParseValue(in.Value)
				if err != nil {
					return err
				}
				current := in.Field.FormatValue(stored[issue.ID][in.Field.ID])
				if in.Expected != nil {
					expected := *in.Expected
					if v, err := in.Field.ParseValue(expected); err == nil {
						expected = in.Field.FormatValue(v)
					}
					if expected != current {
						return &EditConflictError{Name: in.Field.Name, Current: current}
					}
				}
				next := in.Field.FormatValue(value)
				if next == current {
					continue
				}
				if err := issues_model.SetIssueFieldValue(ctx, issue.ID, in.Field, value); err != nil {
					return err
				}
				if _, err := issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{
					Type:     issues_model.CommentTypeIssueField,
					Doer:     doer,
					Repo:     issue.Repo,
					Issue:    issue,
					Content:  in.Field.Name,
					OldTitle: current,
					NewTitle: next,
				}); err != nil {
					return err
				}
			}
			return nil
		})
	})
}
