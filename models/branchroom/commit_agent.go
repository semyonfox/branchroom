// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/container"
)

// CommitAgent links a commit to the agent push that first brought it to the repository.
// Pushing is all the server can prove, the commit's author is whatever the client wrote.
type CommitAgent struct {
	ID        int64  `xorm:"pk autoincr"`
	RepoID    int64  `xorm:"UNIQUE(commit) NOT NULL"`
	SHA       string `xorm:"VARCHAR(64) UNIQUE(commit) NOT NULL"`
	ReceiptID int64  `xorm:"INDEX NOT NULL"`
}

func (CommitAgent) TableName() string { return "branchroom_commit_agent" }

func init() {
	db.RegisterModel(new(CommitAgent))
}

// MarkAgentCommits records the push that brought the commits, a commit that already has one keeps it
func MarkAgentCommits(ctx context.Context, repoID, receiptID int64, shas []string) error {
	for chunk := range slices.Chunk(shas, db.DefaultMaxInSize) {
		var known []string
		if err := db.GetEngine(ctx).Table(new(CommitAgent)).Where("repo_id = ?", repoID).In("sha", chunk).Cols("sha").Find(&known); err != nil {
			return err
		}
		marked := container.SetOf(known...)
		rows := make([]*CommitAgent, 0, len(chunk))
		for _, sha := range chunk {
			if marked.Add(sha) {
				rows = append(rows, &CommitAgent{RepoID: repoID, SHA: sha, ReceiptID: receiptID})
			}
		}
		if len(rows) > 0 {
			if err := db.Insert(ctx, rows); err != nil {
				return err
			}
		}
	}
	return nil
}

// GetPushReceiptsByCommits returns the agent push behind each commit that has one
func GetPushReceiptsByCommits(ctx context.Context, repoID int64, shas []string) (map[string]*PushReceipt, error) {
	type commitReceipt struct {
		SHA         string
		PushReceipt `xorm:"extends"`
	}
	receipts := make(map[string]*PushReceipt)
	err := db.QueryAndProcessByChunk(shas, func(chunk []string) (out []*commitReceipt, err error) {
		err = db.GetEngine(ctx).Table("branchroom_commit_agent").
			Join("INNER", "branchroom_push_receipt", "branchroom_push_receipt.id = branchroom_commit_agent.receipt_id").
			Where("branchroom_commit_agent.repo_id = ?", repoID).In("branchroom_commit_agent.sha", chunk).
			Select("branchroom_commit_agent.sha, branchroom_push_receipt.*").Find(&out)
		return out, err
	}, func(row *commitReceipt) error {
		receipts[row.SHA] = &row.PushReceipt
		return nil
	})
	return receipts, err
}

// DeletePushReceiptsOfRepo removes what agents pushed to a deleted repository
func DeletePushReceiptsOfRepo(ctx context.Context, repoID int64) error {
	return db.DeleteBeans(ctx, &CommitAgent{RepoID: repoID}, &PushReceipt{RepoID: repoID})
}
