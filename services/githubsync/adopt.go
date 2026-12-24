// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"cmp"
	"context"
	"errors"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
)

type markerSource struct {
	author int64 // GitHub user ID
	issue  int64 // local parent of a comment or review
	pull   bool
	commit string
	body   string
}

func (im *importer) adopt(ctx context.Context, kind string, localID, remoteID int64, hash string, source markerSource) (*repo_model.GitHubSyncItem, error) {
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, im.repo.ID, kind, localID)
	if err != nil {
		return nil, err
	}
	if item != nil {
		if item.RemoteID != 0 {
			return nil, nil //nolint:nilnil // already linked to another item
		}
		item.RemoteID, item.Hash = remoteID, cmp.Or(item.Hash, hash) // older pending writes have no hash
		return item, repo_model.UpdateGitHubSyncItem(ctx, item)
	}

	// a backup may predate the pending row. Markers are public, so verify the work and who sent it
	item = &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: kind, LocalID: localID, RemoteID: remoteID, Hash: hash}
	poster, err := im.matchLocal(ctx, item, source)
	if err != nil || poster <= 0 {
		return nil, err
	}
	account, err := repo_model.GetGitHubAccount(ctx, poster)
	if err != nil {
		return nil, err
	}
	sent := account != nil && account.RemoteID == source.author
	if !sent && im.s.Mode == repo_model.GitHubSyncAll && (account == nil || account.Rejected) {
		if im.writerID == 0 {
			me, _, err := im.client.Users.Get(ctx, "")
			if err != nil {
				return nil, classify(err)
			}
			im.writerID = me.GetID()
		}
		sent = source.author == im.writerID
	}
	if !sent {
		return nil, nil //nolint:nilnil // a copied marker
	}
	return item, repo_model.InsertGitHubSyncItem(ctx, item)
}

func (im *importer) matchLocal(ctx context.Context, item *repo_model.GitHubSyncItem, source markerSource) (int64, error) {
	kind, id, hash := item.Kind, item.LocalID, item.Hash
	if id <= 0 || source.author <= 0 {
		return 0, nil
	}
	query := db.GetEngine(ctx).ID(id).Where("original_author_id = 0")
	switch kind {
	case repo_model.GitHubItemIssue:
		issue := new(issues_model.Issue)
		ok, err := query.And("repo_id = ? AND is_pull = ?", im.repo.ID, source.pull).Get(issue)
		if err != nil || !ok {
			return 0, err
		}
		// the issue may have closed or reopened since the backup
		here := textOf(issue)
		item.Hash = here.hash()
		here.closed = !here.closed
		if item.Hash != hash && here.hash() != hash {
			return 0, nil
		}
		return issue.PosterID, nil
	case repo_model.GitHubItemReview:
		review := new(issues_model.Review)
		ok, err := query.And("issue_id = ? AND commit_id = ?", source.issue, source.commit).
			In("type", issues_model.ReviewTypeComment, issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject).Get(review)
		if err != nil || !ok {
			return 0, err
		}
		item.Hash = contentHash(review.Content)
		if item.Hash != hash {
			lines, err := reviewLines(ctx, review)
			if err != nil {
				return 0, err
			}
			if _, matched := reviewText(source.body, lines, item.Hash); !matched {
				return 0, nil
			}
		}
		return review.ReviewerID, nil
	default:
		tp := issues_model.CommentTypeComment
		if kind == repo_model.GitHubItemCode {
			tp = issues_model.CommentTypeCode
		}
		comment := new(issues_model.Comment)
		ok, err := query.And("issue_id = ? AND type = ?", source.issue, tp).Get(comment)
		if err != nil || !ok || contentHash(comment.Content) != hash {
			return 0, err
		}
		return comment.PosterID, nil
	}
}

var errRestored = errors.New("the local copy predates its sync record and the GitHub version has also changed")

// a local edit cannot predate the first export. Recover only the version the mapping confirms
func (ex *exporter) restoreComment(ctx context.Context, item *repo_model.GitHubSyncItem, c *issues_model.Comment, rawBody string) error {
	body, _, _ := splitMarker(ex.s, rawBody)
	if contentHash(body) != item.Hash {
		return errRestored
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := saveHistory(ctx, c.PosterID, c.IssueID, c.ID, c.Content, body); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).ID(c.ID).Cols("content").NoAutoTime().Update(&issues_model.Comment{Content: body})
		return err
	})
}
