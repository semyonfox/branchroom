// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// SavedView stores a reusable issue filter/sort/view preset for a repository.
type SavedView struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	UserID      int64              `xorm:"INDEX NOT NULL"`
	Name        string             `xorm:"VARCHAR(80) NOT NULL"`
	Query       string             `xorm:"TEXT NOT NULL"`
	SortType    string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ViewType    string             `xorm:"VARCHAR(16) NOT NULL DEFAULT 'list'"`
	IsShared    bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func init() {
	db.RegisterModel(new(SavedView))
}

var ErrSavedViewNotExist = util.NewNotExistErrorf("saved view does not exist")

// CreateSavedView validates and inserts a new saved view.
func CreateSavedView(ctx context.Context, view *SavedView) error {
	view.Name = strings.TrimSpace(view.Name)
	if view.Name == "" || len(view.Name) > 80 {
		return util.NewInvalidArgumentErrorf("saved view name must be 1 to 80 characters")
	}
	switch view.ViewType {
	case "", "list", "board", "table":
		if view.ViewType == "" {
			view.ViewType = "list"
		}
	default:
		return util.NewInvalidArgumentErrorf("invalid view type %q", view.ViewType)
	}
	if err := db.Insert(ctx, view); err != nil {
		return fmt.Errorf("CreateSavedView: %w", err)
	}
	return nil
}

// GetSavedViewByID fetches a single saved view by ID.
func GetSavedViewByID(ctx context.Context, id int64) (*SavedView, error) {
	v := new(SavedView)
	has, err := db.GetEngine(ctx).ID(id).Get(v)
	if err != nil {
		return nil, fmt.Errorf("GetSavedViewByID: %w", err)
	}
	if !has {
		return nil, ErrSavedViewNotExist
	}
	return v, nil
}

// ListSavedViews returns shared views for repoID plus personal views created by userID.
func ListSavedViews(ctx context.Context, repoID, userID int64) ([]*SavedView, error) {
	var cond builder.Cond = builder.Eq{"repo_id": repoID}
	if userID > 0 {
		cond = cond.And(builder.Or(builder.Eq{"is_shared": true}, builder.Eq{"user_id": userID}))
	} else {
		cond = cond.And(builder.Eq{"is_shared": true})
	}
	var views []*SavedView
	if err := db.GetEngine(ctx).Where(cond).OrderBy("is_shared DESC, name ASC, id ASC").Find(&views); err != nil {
		return nil, fmt.Errorf("ListSavedViews: %w", err)
	}
	return views, nil
}

// DeleteSavedView deletes a saved view by ID.
func DeleteSavedView(ctx context.Context, id int64) error {
	deleted, err := db.GetEngine(ctx).ID(id).Delete(new(SavedView))
	if err != nil {
		return fmt.Errorf("DeleteSavedView: %w", err)
	}
	if deleted == 0 {
		return ErrSavedViewNotExist
	}
	return nil
}
