// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	issue_indexer "gitea.dev/modules/indexer/issues"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"github.com/google/go-github/v93/github"
)

const perPage = 100

// importer copies what changed on GitHub since the cursor. Webhooks only wake it, it always reads the current state,
// so a replayed or late delivery can not bring an old version back.
type importer struct {
	s        *repo_model.GitHubSync
	repo     *repo_model.Repository
	client   *github.Client
	people   *people
	problems []string
	stopped  bool
	first    bool  // the whole history is being read for the first time
	writerID int64 // owner of the project token on GitHub
	highest  int64 // the newest number on GitHub
	again    *bool // another run has to follow
}

func (im *importer) problem(format string, args ...any) {
	im.problems = append(im.problems, fmt.Sprintf(format, args...))
}

func (im *importer) run(ctx context.Context) error {
	if err := im.claimAuthors(ctx); err != nil {
		return err
	}
	im.first = !im.s.Imported
	since, page := im.s.Cursor.AsTime(), 1
	for {
		opts := &github.IssueListByRepoOptions{State: "all", Sort: "updated", Direction: "asc", ListOptions: github.ListOptions{PerPage: perPage, Page: page}}
		if im.s.Cursor > 0 {
			opts.Since = since.Add(-time.Second) // include writes and retries in the cursor second
		}
		issues, _, err := im.client.Issues.ListByRepo(ctx, im.s.Owner, im.s.Name, opts)
		if err != nil {
			return classify(err)
		}
		next := since
		for _, gi := range issues {
			if gi.GetUpdatedAt().Time.Before(since) {
				continue
			}
			next = gi.GetUpdatedAt().Time
			if err := im.importIssue(ctx, gi); err != nil {
				if errors.Is(err, errGone) {
					// only skip the issue if GitHub confirms the issue itself has gone
					_, _, check := im.client.Issues.Get(ctx, im.s.Owner, im.s.Name, gi.GetNumber())
					if check != nil {
						err = classify(check)
						if errors.Is(err, errGone) {
							im.problem("GitHub #%d: %v", gi.GetNumber(), err)
							continue
						}
					}
				}
				// the cursor stays at this item, so the next run tries it again before anything newer
				im.s.Cursor = timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
				if err := repo_model.UpdateGitHubSyncCols(ctx, im.s, "cursor"); err != nil {
					return err
				}
				if isFatal(err) {
					return err
				}
				im.problem("GitHub #%d: %v", gi.GetNumber(), err)
				im.stopped = true
				return nil
			}
		}
		// asking again from the last updated_at instead of turning pages never skips an item that moved while reading
		if next.After(since) {
			page = 1
		} else {
			page++ // a whole page changed in the same second
		}
		since = next
		if len(issues) < perPage {
			break
		}
		im.s.Cursor = timeutil.TimeStamp(since.Unix())
		if err := repo_model.UpdateGitHubSyncCols(ctx, im.s, "cursor"); err != nil {
			return err
		}
	}
	if !since.IsZero() {
		im.s.Cursor = timeutil.TimeStamp(since.Unix())
	}
	im.s.Imported = true
	return repo_model.UpdateGitHubSyncCols(ctx, im.s, "cursor", "imported")
}

func isFatal(err error) bool {
	_, paused := pausedUntil(err)
	return paused || errors.Is(err, ErrTokenRejected) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (im *importer) importIssue(ctx context.Context, gi *github.Issue) error {
	item, err := repo_model.GetGitHubSyncItemByRemote(ctx, im.repo.ID, repo_model.GitHubItemIssue, int64(gi.GetNumber()))
	if err != nil {
		return err
	}
	body, kind, localID := splitMarker(im.s, gi.GetBody())
	there := issueText{title: util.TruncateRunes(gi.GetTitle(), 255), body: body, closed: gi.GetState() == "closed"}
	if item == nil && kind == repo_model.GitHubItemIssue {
		if item, err = im.adopt(ctx, kind, localID, int64(gi.GetNumber()), there.hash(), markerSource{author: gi.GetUser().GetID(), pull: gi.IsPullRequest()}); err != nil {
			return err
		}
	}
	if item == nil {
		if item, err = im.createIssue(ctx, gi, body, there.hash()); errors.Is(err, errSkipped) {
			return nil
		} else if err != nil {
			return err
		}
	}
	issue, err := issues_model.GetIssueByID(ctx, item.LocalID)
	if issues_model.IsErrIssueNotExist(err) {
		return nil // deleted here, it stays deleted
	} else if err != nil {
		return err
	}
	if item.Hash != there.hash() {
		if err := applyIssue(ctx, item, issue, gi, there, im.s.Mode.WritesDiscussions()); err != nil {
			return err
		}
	}
	since := item.RemoteUpdated
	if gi.GetComments() > 0 {
		if err := im.importComments(ctx, issue, gi.GetNumber(), since); err != nil {
			return err
		}
	}
	if gi.IsPullRequest() {
		if err := im.importPull(ctx, issue, gi.GetNumber(), since); err != nil {
			return err
		}
	}
	item.RemoteUpdated = timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
	if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
		return err
	}
	issue_indexer.UpdateIssueIndexer(ctx, issue.ID)
	return nil
}

// localIndex keeps GitHub's number where it is free, so references like #12 keep pointing at the same item
// or returns the issue an earlier migration copied to that number
func (im *importer) localIndex(ctx context.Context, gi *github.Issue) (int64, *issues_model.Issue, error) {
	number := int64(gi.GetNumber())
	existing, err := issues_model.GetIssueByIndex(ctx, im.repo.ID, number)
	if issues_model.IsErrIssueNotExist(err) {
		return number, nil, nil
	} else if err != nil {
		return 0, nil, err
	}
	if mapped, err := repo_model.GetGitHubSyncItemByLocal(ctx, im.repo.ID, repo_model.GitHubItemIssue, existing.ID); err != nil {
		return 0, nil, err
	} else if mapped == nil && existing.OriginalAuthorID != 0 && existing.OriginalAuthorID == gi.GetUser().GetID() && existing.IsPull == gi.IsPullRequest() &&
		(existing.Title == util.TruncateRunes(gi.GetTitle(), 255) || sameTime(existing.CreatedUnix, gi.GetCreatedAt().Time)) {
		return 0, existing, nil
	}
	if im.repo.IsMirror {
		return 0, nil, nil // a mirror copies GitHub's pull request refs by number, another number would show the wrong commits
	}
	// past every number in use on either side
	if err := issues_model.RecalculateIssueIndexForRepo(ctx, im.repo.ID); err != nil {
		return 0, nil, err
	}
	if err := db.SyncMaxResourceIndex(ctx, "issue_index", im.repo.ID, im.highest); err != nil {
		return 0, nil, err
	}
	index, err := db.GetNextResourceIndex(ctx, "issue_index", im.repo.ID)
	return index, nil, err
}

// sameTime allows a second, GitHub's API is not consistent about it
func sameTime(local timeutil.TimeStamp, remote time.Time) bool {
	return max(int64(local)-remote.Unix(), remote.Unix()-int64(local)) <= 1
}

func (im *importer) readHighest(ctx context.Context) error {
	newest, _, err := im.client.Issues.ListByRepo(ctx, im.s.Owner, im.s.Name, &github.IssueListByRepoOptions{State: "all", Sort: "created", Direction: "desc", ListOptions: github.ListOptions{PerPage: 1}})
	if err != nil {
		return classify(err)
	}
	for _, gi := range newest {
		im.highest = int64(gi.GetNumber())
	}
	return nil
}

func (im *importer) createIssue(ctx context.Context, gi *github.Issue, body, hash string) (*repo_model.GitHubSyncItem, error) {
	number := int64(gi.GetNumber())
	var pull *github.PullRequest
	if gi.IsPullRequest() {
		var err error
		if pull, _, err = im.client.PullRequests.Get(ctx, im.s.Owner, im.s.Name, gi.GetNumber()); err != nil {
			return nil, classify(err)
		}
	}
	if im.highest == 0 {
		if err := im.readHighest(ctx); err != nil {
			return nil, err
		}
	}
	im.highest = max(im.highest, number)
	item := &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: repo_model.GitHubItemIssue, RemoteID: number, Hash: hash, FromGitHub: true}
	existed := false
	err := db.WithTx(ctx, func(ctx context.Context) error {
		index, existing, err := im.localIndex(ctx, gi)
		if err != nil {
			return err
		}
		if existing != nil {
			// copied by an earlier migration from this GitHub repository
			existed = true
			item.LocalID, item.Hash = existing.ID, textOf(existing).hash()
			return repo_model.InsertGitHubSyncItem(ctx, item)
		}
		if index == 0 {
			return nil
		}
		if err := db.SyncMaxResourceIndex(ctx, "issue_index", im.repo.ID, index); err != nil {
			return err
		}
		issue := &issues_model.Issue{
			RepoID:      im.repo.ID,
			Repo:        im.repo,
			Index:       index,
			Title:       util.TruncateRunes(gi.GetTitle(), 255),
			Content:     body,
			IsPull:      pull != nil,
			IsClosed:    gi.GetState() == "closed",
			IsLocked:    gi.GetLocked(),
			CreatedUnix: timeutil.TimeStamp(gi.GetCreatedAt().Unix()),
			UpdatedUnix: timeutil.TimeStamp(gi.GetUpdatedAt().Unix()),
			ClosedUnix:  closedUnix(gi),
		}
		if issue.PosterID, issue.OriginalAuthor, issue.OriginalAuthorID, err = im.author(ctx, gi.GetUser()); err != nil {
			return err
		}
		if pull == nil {
			err = issues_model.InsertIssues(ctx, issue)
		} else {
			err = im.insertPull(ctx, issue, pull)
		}
		if err != nil {
			return err
		}
		if err := issues_model.IncrRepoIssueNumbers(ctx, issue.RepoID, issue.IsPull, true); err != nil {
			return err
		}
		if issue.IsClosed {
			if err := issues_model.IncrRepoIssueNumbers(ctx, issue.RepoID, issue.IsPull, false); err != nil {
				return err
			}
		}
		item.LocalID = issue.ID
		return repo_model.InsertGitHubSyncItem(ctx, item)
	})
	if err != nil {
		return nil, err
	}
	if item.LocalID == 0 {
		im.problem("GitHub #%d was not copied because #%d is already used here", number, number)
		return nil, errSkipped
	}
	if existed {
		return item, nil
	}
	issue, err := issues_model.GetIssueByID(ctx, item.LocalID)
	if err != nil {
		return nil, err
	}
	return item, im.notify(ctx, issue, 0, issue.PosterID, body)
}

func applyIssue(ctx context.Context, item *repo_model.GitHubSyncItem, issue *issues_model.Issue, gi *github.Issue, there issueText, keepLocalEdits bool) error {
	title, body, closed, closedAt := there.title, there.body, there.closed, closedUnix(gi)
	if keepLocalEdits {
		here := textOf(issue)
		local, remote, agreed := here.hashes(), there.hashes(), agreedHashes(item.Hash, here, there)
		// what only changed here stays, export sends it. When both changed the newer one wins and GitHub keeps its own edit history.
		newer := issue.UpdatedUnix > timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
		keeps := func(local, remote, agreed string) bool { return local != agreed && (remote == agreed || newer) }
		if keeps(local.title, remote.title, agreed.title) {
			title = issue.Title
		}
		if keeps(local.body, remote.body, agreed.body) {
			body = issue.Content
		}
		if keeps(local.state, remote.state, agreed.state) {
			closed, closedAt = issue.IsClosed, issue.ClosedUnix
		}
	}
	if issue.IsPull && !closed {
		// merged here while this side was in charge, GitHub still has it open
		merged, err := db.GetEngine(ctx).Where("issue_id = ? AND has_merged = ?", issue.ID, true).Exist(new(issues_model.PullRequest))
		if err != nil {
			return err
		}
		if merged {
			closed, closedAt = true, issue.ClosedUnix
		}
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if issue.Content != body {
			if err := saveHistory(ctx, issue.PosterID, issue.ID, 0, issue.Content, body); err != nil {
				return err
			}
		}
		stateChanged := issue.IsClosed != closed
		issue.Title = title
		issue.Content = body
		issue.IsClosed, issue.ClosedUnix = closed, closedAt
		issue.UpdatedUnix = timeutil.TimeStampNow() // the export cursor follows this clock, not GitHub's
		if _, err := db.GetEngine(ctx).ID(issue.ID).Cols("name", "content", "is_closed", "closed_unix", "updated_unix").NoAutoTime().Update(issue); err != nil {
			return err
		}
		if stateChanged {
			if err := repo_model.UpdateRepoIssueNumbers(ctx, issue.RepoID, issue.IsPull, true); err != nil {
				return err
			}
		}
		item.Hash = there.hash()
		return repo_model.UpdateGitHubSyncItem(ctx, item)
	})
}

func closedUnix(gi *github.Issue) timeutil.TimeStamp {
	if gi.ClosedAt == nil {
		return 0
	}
	return timeutil.TimeStamp(gi.ClosedAt.Unix())
}

// saveHistory keeps the text an import replaces, so nothing written here is lost
func saveHistory(ctx context.Context, posterID, issueID, commentID int64, oldContent, newContent string) error {
	has, err := issues_model.HasIssueContentHistory(ctx, issueID, commentID)
	if err != nil {
		return err
	}
	now := timeutil.TimeStampNow()
	if !has {
		if err := issues_model.SaveIssueContentHistory(ctx, posterID, issueID, commentID, now-1, oldContent, true); err != nil {
			return err
		}
	}
	return issues_model.SaveIssueContentHistory(ctx, user_model.GhostUserID, issueID, commentID, now, newContent, false)
}

func (im *importer) importComments(ctx context.Context, issue *issues_model.Issue, number int, since timeutil.TimeStamp) error {
	opts := &github.IssueListCommentsOptions{Sort: new("created"), Direction: new("asc"), ListOptions: github.ListOptions{PerPage: perPage}}
	if since > 0 {
		opts.Since = since.Add(-1).AsTimePtr()
	}
	for {
		comments, resp, err := im.client.Issues.ListComments(ctx, im.s.Owner, im.s.Name, number, opts)
		if err != nil {
			return classify(err)
		}
		for _, gc := range comments {
			if err := im.importComment(ctx, issue, repo_model.GitHubItemComment, gc.GetID(), gc.GetUser(), "", gc.GetBody(), gc.GetCreatedAt().Time, gc.GetUpdatedAt().Time); err != nil {
				return err
			}
		}
		if resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

func (im *importer) importComment(ctx context.Context, issue *issues_model.Issue, kind string, remoteID int64, author *github.User, prefix, rawBody string, created, updated time.Time) error {
	item, err := repo_model.GetGitHubSyncItemByRemote(ctx, im.repo.ID, kind, remoteID)
	if err != nil {
		return err
	}
	body, markerKind, localID := splitMarker(im.s, rawBody)
	hash := contentHash(body)
	if item == nil && markerKind == kind {
		if item, err = im.adopt(ctx, kind, localID, remoteID, hash, markerSource{author: author.GetID(), issue: issue.ID}); err != nil {
			return err
		}
	}
	if item == nil || item.FromGitHub {
		body = prefix + body
		hash = contentHash(body)
	}
	if item == nil {
		if migrated, err := im.migratedComment(ctx, issue.ID, kind, author, created); err != nil || migrated != 0 {
			if err != nil {
				return err
			}
			return repo_model.InsertGitHubSyncItem(ctx, &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: kind, LocalID: migrated, RemoteID: remoteID, Hash: hash, FromGitHub: true})
		}
		c := &issues_model.Comment{
			Type:        issues_model.CommentTypeComment,
			IssueID:     issue.ID,
			Content:     body,
			CreatedUnix: timeutil.TimeStamp(created.Unix()),
			UpdatedUnix: timeutil.TimeStamp(updated.Unix()),
		}
		if c.PosterID, c.OriginalAuthor, c.OriginalAuthorID, err = im.author(ctx, author); err != nil {
			return err
		}
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			if err := issues_model.InsertIssueComments(ctx, []*issues_model.Comment{c}); err != nil {
				return err
			}
			return repo_model.InsertGitHubSyncItem(ctx, &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: kind, LocalID: c.ID, RemoteID: remoteID, Hash: hash, FromGitHub: true})
		}); err != nil {
			return err
		}
		return im.notify(ctx, issue, c.ID, c.PosterID, body)
	}
	if item.Hash == hash || item.Kind == repo_model.GitHubItemReview {
		return nil
	}
	c, err := issues_model.GetCommentByID(ctx, item.LocalID)
	if issues_model.IsErrCommentNotExist(err) {
		return nil // deleted here, it stays deleted
	} else if err != nil {
		return err
	}
	localHash := contentHash(c.Content)
	if localHash != item.Hash && im.s.Mode.WritesDiscussions() && c.UpdatedUnix > timeutil.TimeStamp(updated.Unix()) {
		return nil
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := saveHistory(ctx, c.PosterID, c.IssueID, c.ID, c.Content, body); err != nil {
			return err
		}
		c.Content, c.UpdatedUnix = body, timeutil.TimeStamp(updated.Unix())
		if _, err := db.GetEngine(ctx).ID(c.ID).Cols("content", "updated_unix").NoAutoTime().Update(c); err != nil {
			return err
		}
		item.Hash = hash
		return repo_model.UpdateGitHubSyncItem(ctx, item)
	})
}

// migratedComment finds the copy an earlier migration made of a GitHub comment, by its author and time
func (im *importer) migratedComment(ctx context.Context, issueID int64, kind string, author *github.User, created time.Time) (int64, error) {
	if author.GetID() <= 0 {
		return 0, nil
	}
	types := []issues_model.CommentType{issues_model.CommentTypeComment}
	if kind == repo_model.GitHubItemCode {
		types = append(types, issues_model.CommentTypeCode) // migrations without a head keep lines as plain comments
	}
	var ids []int64
	err := db.GetEngine(ctx).Table("comment").Where("issue_id = ? AND original_author_id = ? AND created_unix BETWEEN ? AND ?", issueID, author.GetID(), created.Unix()-1, created.Unix()+1).
		In("type", types).
		And("id NOT IN (SELECT local_id FROM branchroom_github_sync_item WHERE repo_id = ? AND kind IN (?, ?))", im.repo.ID, repo_model.GitHubItemComment, repo_model.GitHubItemCode).
		OrderBy("ABS(created_unix - ?)", created.Unix()).Cols("id").Limit(1).Find(&ids)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
}
