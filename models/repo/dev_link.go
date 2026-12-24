// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	"gitea.dev/models/db"
)

// DevLink is the address of a repository's own dev environment, with {url} and {branch} still in it
type DevLink struct {
	RepoID      int64  `xorm:"pk"`
	URLTemplate string `xorm:"TEXT NOT NULL"`
}

func (DevLink) TableName() string { return "branchroom_dev_link" }

func init() {
	db.RegisterModel(new(DevLink))
}

// GetDevLinkTemplate returns an empty string when the repository has no link
func GetDevLinkTemplate(ctx context.Context, repoID int64) (string, error) {
	link := &DevLink{}
	_, err := db.GetEngine(ctx).ID(repoID).Get(link)
	return link.URLTemplate, err
}

// SetDevLinkTemplate removes the link when the template is empty
func SetDevLinkTemplate(ctx context.Context, repoID int64, urlTemplate string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).ID(repoID).Delete(new(DevLink)); err != nil {
			return err
		}
		if urlTemplate == "" {
			return nil
		}
		return db.Insert(ctx, &DevLink{RepoID: repoID, URLTemplate: urlTemplate})
	})
}
