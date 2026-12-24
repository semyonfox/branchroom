// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"

	"github.com/google/go-github/v93/github"
)

func reviewType(state string) (issues_model.ReviewType, bool) {
	switch state {
	case "APPROVED":
		return issues_model.ReviewTypeApprove, true
	case "CHANGES_REQUESTED":
		return issues_model.ReviewTypeReject, true
	case "COMMENTED", "DISMISSED":
		return issues_model.ReviewTypeComment, true
	}
	return 0, false // pending reviews are private to their author
}

// importReviews keeps every review as GitHub's, never as a person here, and never official,
// so an approval on GitHub can not satisfy branch protection here
func (im *importer) importReviews(ctx context.Context, issue *issues_model.Issue, number int) error {
	opts := &github.ListOptions{PerPage: perPage}
	for {
		reviews, resp, err := im.client.PullRequests.ListReviews(ctx, im.s.Owner, im.s.Name, number, opts)
		if err != nil {
			return classify(err)
		}
		for _, gr := range reviews {
			tp, ok := reviewType(gr.GetState())
			if !ok {
				continue
			}
			item, err := repo_model.GetGitHubSyncItemByRemote(ctx, im.repo.ID, repo_model.GitHubItemReview, gr.GetID())
			if err != nil {
				return err
			}
			body, kind, localID := splitMarker(im.s, gr.GetBody())
			if item != nil {
				if err := im.updateReview(ctx, item, gr, body); err != nil {
					return err
				}
				continue
			}
			if kind == repo_model.GitHubItemReview {
				source := markerSource{author: gr.GetUser().GetID(), issue: issue.ID, commit: gr.GetCommitID(), body: body}
				if adopted, err := im.adopt(ctx, kind, localID, gr.GetID(), contentHash(body), source); err != nil {
					return err
				} else if adopted != nil {
					continue
				}
			}
			if migrated, err := im.migratedReview(ctx, issue.ID, gr); err != nil {
				return err
			} else if migrated != 0 {
				if err := repo_model.InsertGitHubSyncItem(ctx, &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: repo_model.GitHubItemReview, LocalID: migrated, RemoteID: gr.GetID(), Hash: contentHash(body), FromGitHub: true}); err != nil {
					return err
				}
				continue
			}
			review := &issues_model.Review{
				Type:             tp,
				IssueID:          issue.ID,
				ReviewerID:       user_model.GhostUserID,
				OriginalAuthor:   gr.GetUser().GetLogin(),
				OriginalAuthorID: gr.GetUser().GetID(),
				Content:          body,
				CommitID:         gr.GetCommitID(),
				Official:         false,
				Dismissed:        gr.GetState() == "DISMISSED",
				CreatedUnix:      timeutil.TimeStamp(gr.GetSubmittedAt().Unix()),
				UpdatedUnix:      timeutil.TimeStamp(gr.GetSubmittedAt().Unix()),
			}
			if err := db.WithTx(ctx, func(ctx context.Context) error {
				if err := issues_model.InsertReviews(ctx, []*issues_model.Review{review}); err != nil {
					return err
				}
				return repo_model.InsertGitHubSyncItem(ctx, &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: repo_model.GitHubItemReview, LocalID: review.ID, RemoteID: gr.GetID(), Hash: contentHash(body), FromGitHub: true})
			}); err != nil {
				return err
			}
		}
		if resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

// updateReview takes over a dismissal, and an edit of what was written on GitHub
func (im *importer) updateReview(ctx context.Context, item *repo_model.GitHubSyncItem, gr *github.PullRequestReview, body string) error {
	dismissed := gr.GetState() == "DISMISSED" && (item.FromGitHub || im.s.Mode.OwnsMerges())
	edited := item.FromGitHub && item.Hash != contentHash(body)
	if !dismissed && !edited {
		return nil
	}
	review, err := issues_model.GetReviewByID(ctx, item.LocalID)
	if issues_model.IsErrReviewNotExist(err) {
		return nil // deleted here, it stays deleted
	} else if err != nil {
		return err
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if dismissed {
			if err := issues_model.DismissReview(ctx, review, true); err != nil {
				return err
			}
		}
		if !edited {
			return nil
		}
		if err := setReviewText(ctx, review.ID, body); err != nil {
			return err
		}
		item.Hash = contentHash(body)
		return repo_model.UpdateGitHubSyncItem(ctx, item)
	})
}

func setReviewText(ctx context.Context, id int64, body string) error {
	if _, err := db.GetEngine(ctx).ID(id).Cols("content").NoAutoTime().Update(&issues_model.Review{Content: body}); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("review_id = ? AND type = ?", id, issues_model.CommentTypeReview).Cols("content").NoAutoTime().Update(&issues_model.Comment{Content: body})
	return err
}

// migratedReview finds the copy an earlier migration made of a GitHub review, by its author and time
func (im *importer) migratedReview(ctx context.Context, issueID int64, gr *github.PullRequestReview) (int64, error) {
	if gr.GetUser().GetID() <= 0 {
		return 0, nil
	}
	var ids []int64
	err := db.GetEngine(ctx).Table("review").Where("issue_id = ? AND original_author_id = ? AND created_unix BETWEEN ? AND ?", issueID, gr.GetUser().GetID(), gr.GetSubmittedAt().Unix()-1, gr.GetSubmittedAt().Unix()+1).
		And("id NOT IN (SELECT local_id FROM branchroom_github_sync_item WHERE repo_id = ? AND kind = ?)", im.repo.ID, repo_model.GitHubItemReview).
		OrderBy("ABS(created_unix - ?)", gr.GetSubmittedAt().Unix()).Cols("id").Limit(1).Find(&ids)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
}
