// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"

	"github.com/google/go-github/v93/github"
)

// exporter writes what changed here since the local cursor. Each create is recorded as pending before it is sent,
// and carries a marker, so after a crash the next import adopts what GitHub has instead of sending it again.
type exporter struct {
	s        *repo_model.GitHubSync
	repo     *repo_model.Repository
	client   *github.Client
	self     int64 // the person here who signed in with the token's GitHub account, if anyone did
	problems []string
}

func (ex *exporter) problem(format string, args ...any) {
	ex.problems = append(ex.problems, fmt.Sprintf(format, args...))
}

func (ex *exporter) run(ctx context.Context) error {
	me, _, err := ex.client.Users.Get(ctx, "")
	if err != nil {
		return classify(err)
	}
	if ex.self, err = user_model.GetUserIDByExternalUserID(ctx, structs.GithubService.Name(), strconv.FormatInt(me.GetID(), 10)); err != nil {
		return err
	}
	now := timeutil.TimeStampNow()
	after, afterID := ex.s.LocalCursor, int64(0)
	for {
		issues := make([]*issues_model.Issue, 0, perPage)
		if err := db.GetEngine(ctx).Where("repo_id = ? AND (updated_unix > ? OR (updated_unix = ? AND id > ?))", ex.repo.ID, after, after, afterID).
			OrderBy("updated_unix, id").Limit(perPage).Find(&issues); err != nil {
			return err
		}
		for _, issue := range issues {
			if err := ex.exportIssue(ctx, issue); err != nil {
				if isFatal(err) {
					return err
				}
				ex.problem("#%d: %v", issue.Index, err)
				return nil // the cursor stays here, the next run tries it again
			}
			after, afterID = issue.UpdatedUnix, issue.ID
			if cursor := min(issue.UpdatedUnix, now); cursor > ex.s.LocalCursor { // an imported time may be ahead of this clock
				ex.s.LocalCursor = cursor
				if err := repo_model.UpdateGitHubSyncCols(ctx, ex.s, "local_cursor"); err != nil {
					return err
				}
			}
		}
		if len(issues) < perPage {
			return nil
		}
	}
}

// attribution names who wrote it here, unless they wrote it as the token's own GitHub account
func (ex *exporter) attribution(ctx context.Context, verb string, posterID int64, agentKind string, targetID int64) (string, error) {
	if posterID == ex.self {
		if agent, err := branchroom_model.GetAgentAction(ctx, agentKind, targetID); err != nil || agent == nil {
			return "", err
		}
	}
	_, poster, err := user_model.GetPossibleUserByID(ctx, posterID)
	if err != nil {
		return "", err
	}
	agent, err := branchroom_model.GetAgentAction(ctx, agentKind, targetID)
	if err != nil {
		return "", err
	}
	if agent != nil {
		return fmt.Sprintf("%s by the agent %s for %s on %s", verb, agent.Agent, poster.Name, ProductName), nil
	}
	return fmt.Sprintf("%s by %s on %s", verb, poster.Name, ProductName), nil
}

func (ex *exporter) exportIssue(ctx context.Context, issue *issues_model.Issue) error {
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemIssue, issue.ID)
	if err != nil {
		return err
	}
	hash := issueHash(issue.Title, issue.Content, issue.IsClosed)
	if item == nil || item.RemoteID == 0 {
		if issue.OriginalAuthorID != 0 && item == nil {
			return nil // it came from another forge and is not this side's to publish
		}
		if item, err = ex.createIssue(ctx, issue, item, hash); errors.Is(err, errSkipped) {
			return nil
		} else if err != nil {
			return err
		}
	} else if item.Hash != hash {
		body := issue.Content
		if !item.FromGitHub {
			attribution, err := ex.attribution(ctx, "Written", issue.PosterID, "issue", issue.ID)
			if err != nil {
				return err
			}
			body = withMarker(ex.s, repo_model.GitHubItemIssue, issue.ID, body, attribution)
		}
		state := map[bool]string{false: "open", true: "closed"}[issue.IsClosed]
		gi, _, err := ex.client.Issues.Update(ctx, ex.s.Owner, ex.s.Name, int(item.RemoteID), github.UpdateIssueRequest{Title: &issue.Title, Body: &body, State: &state})
		if err != nil {
			return classify(err)
		}
		item.Hash, item.RemoteUpdated = hash, timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
		if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
			return err
		}
	}
	if err := ex.exportComments(ctx, issue, int(item.RemoteID)); err != nil {
		return err
	}
	if issue.IsPull {
		return ex.exportReviews(ctx, issue, int(item.RemoteID))
	}
	return nil
}

// pending records a write before it is sent, so a crash can never leave a GitHub item without a local record
func pending(ctx context.Context, item *repo_model.GitHubSyncItem, repoID int64, kind string, localID int64) (*repo_model.GitHubSyncItem, error) {
	if item != nil {
		return item, nil
	}
	item = &repo_model.GitHubSyncItem{RepoID: repoID, Kind: kind, LocalID: localID}
	return item, repo_model.InsertGitHubSyncItem(ctx, item)
}

func (ex *exporter) createIssue(ctx context.Context, issue *issues_model.Issue, item *repo_model.GitHubSyncItem, hash string) (*repo_model.GitHubSyncItem, error) {
	var pr *issues_model.PullRequest
	if issue.IsPull {
		var err error
		if pr, err = issues_model.GetPullRequestByIssueIDWithNoAttributes(ctx, issue.ID); err != nil {
			return nil, err
		}
		if pr.HeadRepoID != pr.BaseRepoID || pr.Flow != issues_model.PullRequestFlowGithub {
			ex.problem("#%d is not sent, a pull request from a fork or AGit can not be opened on GitHub from here", issue.Index)
			return nil, errSkipped
		}
		if revParse(ctx, ex.repo, hiddenPrefix+"heads/"+pr.HeadBranch) == "" {
			return nil, fmt.Errorf("waiting for the branch %s to reach GitHub", pr.HeadBranch)
		}
	}
	attribution, err := ex.attribution(ctx, "Written", issue.PosterID, "issue", issue.ID)
	if err != nil {
		return nil, err
	}
	body := withMarker(ex.s, repo_model.GitHubItemIssue, issue.ID, issue.Content, attribution)
	if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemIssue, issue.ID); err != nil {
		return nil, err
	}
	var number int
	var updated timeutil.TimeStamp
	if pr != nil {
		gp, _, err := ex.client.PullRequests.Create(ctx, ex.s.Owner, ex.s.Name, github.CreatePullRequest{Title: &issue.Title, Head: pr.HeadBranch, Base: pr.BaseBranch, Body: &body})
		if err != nil {
			return nil, classify(err)
		}
		number, updated = gp.GetNumber(), timeutil.TimeStamp(gp.GetUpdatedAt().Unix())
	} else {
		gi, _, err := ex.client.Issues.Create(ctx, ex.s.Owner, ex.s.Name, github.CreateIssueRequest{Title: issue.Title, Body: &body})
		if err != nil {
			return nil, classify(err)
		}
		number, updated = gi.GetNumber(), timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
	}
	item.RemoteID, item.Hash, item.RemoteUpdated = int64(number), issueHash(issue.Title, issue.Content, false), updated
	if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
		return nil, err
	}
	if issue.IsClosed {
		state := "closed"
		if _, _, err := ex.client.Issues.Update(ctx, ex.s.Owner, ex.s.Name, number, github.UpdateIssueRequest{State: &state}); err != nil {
			return nil, classify(err)
		}
		item.Hash = hash
		return item, repo_model.UpdateGitHubSyncItem(ctx, item)
	}
	return item, nil
}

func (ex *exporter) exportComments(ctx context.Context, issue *issues_model.Issue, number int) error {
	comments := make([]*issues_model.Comment, 0, 8)
	if err := db.GetEngine(ctx).Where("issue_id = ? AND type = ?", issue.ID, issues_model.CommentTypeComment).OrderBy("id").Find(&comments); err != nil {
		return err
	}
	for _, c := range comments {
		item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemComment, c.ID)
		if err != nil {
			return err
		}
		if item == nil {
			// a line comment imported from GitHub is a plain comment here, mapped under its own kind
			if item, err = repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemCode, c.ID); err != nil {
				return err
			} else if item != nil {
				continue
			}
		}
		hash := contentHash(c.Content)
		if item != nil && item.RemoteID != 0 && item.Hash == hash {
			continue
		}
		if c.OriginalAuthorID != 0 && (item == nil || item.RemoteID == 0) {
			continue
		}
		body := c.Content
		if item == nil || !item.FromGitHub {
			attribution, err := ex.attribution(ctx, "Written", c.PosterID, "comment", c.ID)
			if err != nil {
				return err
			}
			body = withMarker(ex.s, repo_model.GitHubItemComment, c.ID, body, attribution)
		}
		var gc *github.IssueComment
		if item != nil && item.RemoteID != 0 {
			gc, _, err = ex.client.Issues.UpdateComment(ctx, ex.s.Owner, ex.s.Name, item.RemoteID, github.IssueCommentRequest{Body: body})
		} else {
			if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemComment, c.ID); err != nil {
				return err
			}
			gc, _, err = ex.client.Issues.CreateComment(ctx, ex.s.Owner, ex.s.Name, number, github.IssueCommentRequest{Body: body})
		}
		if err != nil {
			return classify(err)
		}
		item.RemoteID, item.Hash, item.RemoteUpdated = gc.GetID(), hash, timeutil.TimeStamp(gc.GetUpdatedAt().Unix())
		if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}

// exportReviews sends a verdict as a verdict only when its author is the token's own GitHub account and no agent
// wrote it, anything else becomes a comment that says who decided what here
func (ex *exporter) exportReviews(ctx context.Context, issue *issues_model.Issue, number int) error {
	reviews := make([]*issues_model.Review, 0, 4)
	if err := db.GetEngine(ctx).Where("issue_id = ? AND original_author_id = 0", issue.ID).
		In("type", issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment).OrderBy("id").Find(&reviews); err != nil {
		return err
	}
	for _, r := range reviews {
		item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemReview, r.ID)
		if err != nil {
			return err
		}
		if item != nil && item.RemoteID != 0 {
			continue // GitHub keeps a submitted review's verdict, only its text could change
		}
		agent, err := branchroom_model.GetAgentAction(ctx, "review", r.ID)
		if err != nil {
			return err
		}
		event, verb := "COMMENT", "Commented"
		switch r.Type {
		case issues_model.ReviewTypeApprove:
			verb = "Approved"
		case issues_model.ReviewTypeReject:
			verb = "Changes requested"
		}
		if r.ReviewerID == ex.self && agent == nil && r.Type != issues_model.ReviewTypeComment {
			event = map[issues_model.ReviewType]string{issues_model.ReviewTypeApprove: "APPROVE", issues_model.ReviewTypeReject: "REQUEST_CHANGES"}[r.Type]
		}
		attribution, err := ex.attribution(ctx, verb, r.ReviewerID, "review", r.ID)
		if err != nil {
			return err
		}
		if event == "COMMENT" && attribution == "" && r.Type != issues_model.ReviewTypeComment {
			attribution = verb + " on " + ProductName
		}
		body := withMarker(ex.s, repo_model.GitHubItemReview, r.ID, r.Content, attribution)
		if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemReview, r.ID); err != nil {
			return err
		}
		req := &github.PullRequestReviewRequest{Body: &body, Event: &event}
		if objectFormat := git.ObjectFormatFromName(ex.repo.ObjectFormatName); git.IsStringValidObjectID(objectFormat, r.CommitID) {
			req.CommitID = &r.CommitID
		}
		gr, _, err := ex.client.PullRequests.CreateReview(ctx, ex.s.Owner, ex.s.Name, number, req)
		if err != nil {
			return classify(err)
		}
		item.RemoteID, item.Hash = gr.GetID(), contentHash(r.Content)
		if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}
