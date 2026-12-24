// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/git"

	"xorm.io/xorm"
)

type commitAgentMigration struct {
	ID        int64  `xorm:"pk autoincr"`
	RepoID    int64  `xorm:"UNIQUE(commit) NOT NULL"`
	SHA       string `xorm:"VARCHAR(64) UNIQUE(commit) NOT NULL"`
	ReceiptID int64  `xorm:"INDEX NOT NULL"`
}

func (commitAgentMigration) TableName() string { return "branchroom_commit_agent" }

// AddBranchroomCommitAgent carries over the pushed tips, the commits below them in old pushes can't be recovered.
// An old push that made a branch is left out, its tip may have been there before
func AddBranchroomCommitAgent(_ context.Context, x base.EngineMigration) error {
	if _, err := x.SyncWithOptions(xorm.SyncOptions{IgnoreDropIndices: true, IgnoreConstrains: true}, new(commitAgentMigration)); err != nil {
		return err
	}
	none1, none256 := git.Sha1ObjectFormat.EmptyObjectID().String(), git.Sha256ObjectFormat.EmptyObjectID().String()
	_, err := x.Exec(`INSERT INTO branchroom_commit_agent (repo_id, sha, receipt_id)
		SELECT repo_id, new_sha, MIN(id) FROM branchroom_push_receipt
		WHERE new_sha NOT IN ('', ?, ?) AND old_sha NOT IN ('', ?, ?) AND NOT EXISTS (
			SELECT 1 FROM branchroom_commit_agent AS marked WHERE marked.repo_id = branchroom_push_receipt.repo_id AND marked.sha = branchroom_push_receipt.new_sha
		) GROUP BY repo_id, new_sha`, none1, none256, none1, none256)
	return err
}
