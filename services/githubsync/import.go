// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	issue_indexer "gitea.dev/modules/indexer/issues"
	"gitea.dev/modules/structs"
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
	problems []string
	changed  bool
	stopped  bool
	highest  int64 // the newest number on GitHub
}

func (im *importer) problem(format string, args ...any) {
	im.problems = append(im.problems, fmt.Sprintf(format, args...))
}

func (im *importer) run(ctx context.Context) error {
	since, page := im.s.Cursor.AsTime(), 1
	for {
		opts := &github.IssueListByRepoOptions{State: "all", Sort: "updated", Direction: "asc", ListOptions: github.ListOptions{PerPage: perPage, Page: page}}
		if im.s.Cursor > 0 {
			opts.Since = since
		}
		issues, _, err := im.client.Issues.ListByRepo(ctx, im.s.Owner, im.s.Name, opts)
		if err != nil {
			return classify(err)
		}
		next := since
		for _, gi := range issues {
			if err := im.importIssue(ctx, gi); err != nil {
				if isFatal(err) {
					return err
				}
				// the cursor stays at this item, so the next run tries it again before anything newer
				im.problem("GitHub #%d: %v", gi.GetNumber(), err)
				im.stopped = true
				im.s.Cursor = timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
				return repo_model.UpdateGitHubSyncCols(ctx, im.s, "cursor")
			}
			next = gi.GetUpdatedAt().Time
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
	return repo_model.UpdateGitHubSyncCols(ctx, im.s, "cursor")
}

func isFatal(err error) bool {
	_, paused := pausedUntil(err)
	return paused || errors.Is(err, ErrTokenRejected) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// author maps a GitHub account to the person here who signed in with it, otherwise it keeps GitHub's name
func (im *importer) author(ctx context.Context, u *github.User) (posterID int64, name string, externalID int64, err error) {
	if u == nil {
		return user_model.GhostUserID, "", 0, nil
	}
	localID, err := user_model.GetUserIDByExternalUserID(ctx, structs.GithubService.Name(), strconv.FormatInt(u.GetID(), 10))
	if err != nil {
		return 0, "", 0, err
	}
	if localID > 0 {
		return localID, "", 0, nil
	}
	return user_model.GhostUserID, u.GetLogin(), u.GetID(), nil
}

func (im *importer) importIssue(ctx context.Context, gi *github.Issue) error {
	item, err := repo_model.GetGitHubSyncItemByRemote(ctx, im.repo.ID, repo_model.GitHubItemIssue, int64(gi.GetNumber()))
	if err != nil {
		return err
	}
	body, kind, localID := splitMarker(im.s, gi.GetBody())
	remoteHash := issueHash(gi.GetTitle(), body, gi.GetState() == "closed")
	if item == nil && kind == repo_model.GitHubItemIssue {
		if item, err = adopt(ctx, im.repo.ID, kind, localID, int64(gi.GetNumber()), remoteHash); err != nil {
			return err
		}
	}
	if item == nil {
		if item, err = im.createIssue(ctx, gi, body, remoteHash); errors.Is(err, errSkipped) {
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
	if item.Hash != remoteHash {
		if err := im.updateIssue(ctx, item, issue, gi, body, remoteHash); err != nil {
			return err
		}
	}
	since := item.RemoteUpdated
	if err := im.importComments(ctx, issue, gi.GetNumber(), since); err != nil {
		return err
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

// adopt links a write whose answer was lost to what GitHub made of it. Markers are public and anyone on GitHub can
// write one, so only a write recorded here as pending is taken, anything else returns nil and is imported as usual.
func adopt(ctx context.Context, repoID int64, kind string, localID, remoteID int64, hash string) (*repo_model.GitHubSyncItem, error) {
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, repoID, kind, localID)
	if err != nil {
		return nil, err
	}
	if item == nil || item.RemoteID != 0 {
		return nil, nil //nolint:nilnil // nil means there is nothing to adopt
	}
	item.RemoteID, item.Hash = remoteID, hash
	return item, repo_model.UpdateGitHubSyncItem(ctx, item)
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
	// past every number in use on either side, the counter does not know about numbers this import kept from GitHub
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
	err := db.WithTx(ctx, func(ctx context.Context) error {
		index, existing, err := im.localIndex(ctx, gi)
		if err != nil {
			return err
		}
		if existing != nil {
			// copied by an earlier migration from this GitHub repository
			item.LocalID, item.Hash = existing.ID, issueHash(existing.Title, existing.Content, existing.IsClosed)
			return repo_model.InsertGitHubSyncItem(ctx, item)
		}
		if index == 0 {
			return nil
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
	im.changed = true
	return item, nil
}

func (im *importer) insertPull(ctx context.Context, issue *issues_model.Issue, pull *github.PullRequest) error {
	pr := &issues_model.PullRequest{
		HeadRepoID: im.repo.ID,
		BaseRepoID: im.repo.ID,
		HeadBranch: pull.GetHead().GetRef(),
		BaseBranch: pull.GetBase().GetRef(),
		Index:      issue.Index,
		HasMerged:  pull.GetMerged(),
		Status:     issues_model.PullRequestStatusChecking,
		Flow:       issues_model.PullRequestFlowGithub,
		Issue:      issue,
	}
	if pull.GetHead().GetRepo().GetID() != pull.GetBase().GetRepo().GetID() {
		// a fork's branch exists only as GitHub's pull request ref, Actions treats such heads as untrusted
		pr.HeadBranch = pull.GetHead().GetLabel()
		pr.Flow = issues_model.PullRequestFlowAGit
	}
	if pr.HasMerged {
		pr.MergedUnix = timeutil.TimeStamp(pull.GetMergedAt().Unix())
		pr.MergedCommitID = pull.GetMergeCommitSHA()
		pr.MergerID = user_model.GhostUserID
	}
	if err := im.updatePullHead(ctx, pr, pull); err != nil {
		return err
	}
	return issues_model.InsertPullRequests(ctx, pr)
}

// updatePullHead points this pull request's head ref at GitHub's head, from the refs sync fetched
func (im *importer) updatePullHead(ctx context.Context, pr *issues_model.PullRequest, pull *github.PullRequest) error {
	head := pull.GetHead().GetSHA()
	if !im.repo.IsMirror { // a mirror fetches refs/pull/* from GitHub itself
		if _, _, err := gitcmd.NewCommand("update-ref").AddDynamicArguments(pr.GetGitHeadRefName(), head).WithRepo(im.repo).RunStdString(ctx); err != nil {
			return fmt.Errorf("the head commit %s of the pull request has not arrived yet", head)
		}
	}
	base, err := git.MergeBase(ctx, im.repo, git.BranchPrefix+pr.BaseBranch, head)
	if err == nil {
		pr.MergeBase = base
	}
	return nil
}

func (im *importer) updateIssue(ctx context.Context, item *repo_model.GitHubSyncItem, issue *issues_model.Issue, gi *github.Issue, body, hash string) error {
	localHash := issueHash(issue.Title, issue.Content, issue.IsClosed)
	if localHash != item.Hash && localHash != hash && im.s.Mode.WritesDiscussions() && issue.UpdatedUnix > timeutil.TimeStamp(gi.GetUpdatedAt().Unix()) {
		return nil // both changed and this side is newer, export sends it and GitHub keeps its own edit history
	}
	im.changed = true
	return db.WithTx(ctx, func(ctx context.Context) error {
		if issue.Content != body {
			if err := saveHistory(ctx, issue.PosterID, issue.ID, 0, issue.Content, body); err != nil {
				return err
			}
		}
		issue.Title = util.TruncateRunes(gi.GetTitle(), 255)
		issue.Content = body
		issue.IsClosed = gi.GetState() == "closed"
		issue.ClosedUnix = closedUnix(gi)
		issue.UpdatedUnix = timeutil.TimeStampNow() // the export cursor follows this clock, not GitHub's
		if _, err := db.GetEngine(ctx).ID(issue.ID).Cols("name", "content", "is_closed", "closed_unix", "updated_unix").NoAutoTime().Update(issue); err != nil {
			return err
		}
		item.Hash = hash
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
		opts.Since = new(since.AsTime())
	}
	for {
		comments, resp, err := im.client.Issues.ListComments(ctx, im.s.Owner, im.s.Name, number, opts)
		if err != nil {
			return classify(err)
		}
		for _, gc := range comments {
			if err := im.importComment(ctx, issue, repo_model.GitHubItemComment, gc.GetID(), gc.GetUser(), gc.GetBody(), gc.GetCreatedAt().Time, gc.GetUpdatedAt().Time); err != nil {
				return err
			}
		}
		if resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

func (im *importer) importComment(ctx context.Context, issue *issues_model.Issue, kind string, remoteID int64, author *github.User, rawBody string, created, updated time.Time) error {
	item, err := repo_model.GetGitHubSyncItemByRemote(ctx, im.repo.ID, kind, remoteID)
	if err != nil {
		return err
	}
	body, markerKind, localID := splitMarker(im.s, rawBody)
	hash := contentHash(body)
	if item == nil && markerKind == kind {
		if adopted, err := adopt(ctx, im.repo.ID, kind, localID, remoteID, hash); err != nil || adopted != nil {
			return err
		}
	}
	if item == nil {
		if migrated, err := im.migratedComment(ctx, issue.ID, author, created); err != nil || migrated != 0 {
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
		return db.WithTx(ctx, func(ctx context.Context) error {
			if err := issues_model.InsertIssueComments(ctx, []*issues_model.Comment{c}); err != nil {
				return err
			}
			return repo_model.InsertGitHubSyncItem(ctx, &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: kind, LocalID: c.ID, RemoteID: remoteID, Hash: hash, FromGitHub: true})
		})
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

func (im *importer) importPull(ctx context.Context, issue *issues_model.Issue, number int, since timeutil.TimeStamp) error {
	pr, err := issues_model.GetPullRequestByIssueIDWithNoAttributes(ctx, issue.ID)
	if err != nil {
		return err
	}
	pull, _, err := im.client.PullRequests.Get(ctx, im.s.Owner, im.s.Name, number)
	if err != nil {
		return classify(err)
	}
	oldHead := revParse(ctx, im.repo, pr.GetGitHeadRefName())
	if err := im.updatePullHead(ctx, pr, pull); err != nil {
		return err
	}
	pr.HasMerged = pull.GetMerged()
	if pr.HasMerged {
		pr.MergedUnix = timeutil.TimeStamp(pull.GetMergedAt().Unix())
		pr.MergedCommitID = pull.GetMergeCommitSHA()
		pr.MergerID = user_model.GhostUserID
	}
	if oldHead != pull.GetHead().GetSHA() || pr.HasMerged {
		if err := pr.UpdateCols(ctx, "merge_base", "has_merged", "merged_unix", "merged_commit_id", "merger_id"); err != nil {
			return err
		}
	}
	if err := im.importReviews(ctx, issue, number); err != nil {
		return err
	}
	opts := &github.PullRequestListCommentsOptions{Sort: "created", Direction: "asc", ListOptions: github.ListOptions{PerPage: perPage}}
	if since > 0 {
		opts.Since = since.AsTime()
	}
	for {
		comments, resp, err := im.client.PullRequests.ListComments(ctx, im.s.Owner, im.s.Name, number, opts)
		if err != nil {
			return classify(err)
		}
		for _, gc := range comments {
			body := fmt.Sprintf("Comment on `%s` line %d:\n\n%s", util.PathJoinRel(gc.GetPath()), gc.GetLine(), gc.GetBody())
			if err := im.importComment(ctx, issue, repo_model.GitHubItemCode, gc.GetID(), gc.GetUser(), body, gc.GetCreatedAt().Time, gc.GetUpdatedAt().Time); err != nil {
				return err
			}
		}
		if resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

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
				continue
			}
			if kind == repo_model.GitHubItemReview {
				if adopted, err := adopt(ctx, im.repo.ID, kind, localID, gr.GetID(), contentHash(body)); err != nil {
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

// migratedReview finds the copy an earlier migration made of a GitHub review, by its author and time
func (im *importer) migratedReview(ctx context.Context, issueID int64, gr *github.PullRequestReview) (int64, error) {
	var ids []int64
	err := db.GetEngine(ctx).Table("review").Where("issue_id = ? AND original_author_id = ? AND created_unix BETWEEN ? AND ?", issueID, gr.GetUser().GetID(), gr.GetSubmittedAt().Unix()-1, gr.GetSubmittedAt().Unix()+1).
		And("id NOT IN (SELECT local_id FROM branchroom_github_sync_item WHERE repo_id = ? AND kind = ?)", im.repo.ID, repo_model.GitHubItemReview).
		OrderBy("ABS(created_unix - ?)", gr.GetSubmittedAt().Unix()).Cols("id").Limit(1).Find(&ids)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
}

// migratedComment finds the copy an earlier migration made of a GitHub comment, by its author and time
func (im *importer) migratedComment(ctx context.Context, issueID int64, author *github.User, created time.Time) (int64, error) {
	var ids []int64
	err := db.GetEngine(ctx).Table("comment").Where("issue_id = ? AND original_author_id = ? AND created_unix BETWEEN ? AND ?", issueID, author.GetID(), created.Unix()-1, created.Unix()+1).
		And("id NOT IN (SELECT local_id FROM branchroom_github_sync_item WHERE repo_id = ? AND kind IN (?, ?))", im.repo.ID, repo_model.GitHubItemComment, repo_model.GitHubItemCode).
		OrderBy("ABS(created_unix - ?)", created.Unix()).Cols("id").Limit(1).Find(&ids)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
}
