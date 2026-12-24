// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"github.com/google/go-github/v93/github"
)

// exporter writes what changed here since the local cursor. Each create is recorded as pending before it is sent,
// and carries a marker, so after a crash the next import adopts what GitHub has instead of sending it again.
type exporter struct {
	s        *repo_model.GitHubSync
	repo     *repo_model.Repository
	client   *github.Client // the project's token
	people   *people
	self     int64 // the person here who owns the project's token, if anyone does
	senders  map[int64]*sender
	problems []string
	again    *bool // another run has to follow
}

// sender is the GitHub account a write goes out from
type sender struct {
	client  *github.Client
	account *repo_model.GitHubAccount // nil for the project's token
}

func (ex *exporter) problem(format string, args ...any) {
	ex.problems = append(ex.problems, fmt.Sprintf(format, args...))
}

func (ex *exporter) run(ctx context.Context) error {
	if ex.s.Mode != repo_model.GitHubSyncWork {
		me, _, err := ex.client.Users.Get(ctx, "")
		if err != nil {
			return classify(err)
		}
		if ex.self, err = ex.people.find(ctx, me.GetID()); err != nil {
			return err
		}
	}
	now := timeutil.TimeStampNow()
	after, afterID := ex.s.LocalCursor, int64(0)
	held := false
	for {
		issues := make([]*issues_model.Issue, 0, perPage)
		if err := db.GetEngine(ctx).Where("repo_id = ? AND (updated_unix > ? OR (updated_unix = ? AND id > ?))", ex.repo.ID, after, after, afterID).
			OrderBy("updated_unix, id").Limit(perPage).Find(&issues); err != nil {
			return err
		}
		for _, issue := range issues {
			after, afterID = issue.UpdatedUnix, issue.ID
			err := ex.exportIssue(ctx, issue)
			if errors.Is(err, errGone) {
				ex.problem("#%d: %v, what is written on it here stays here", issue.Index, errGone)
				err = ex.giveUp(ctx, issue)
			}
			if err != nil {
				if isFatal(err) {
					return err
				}
				ex.problem("#%d: %v", issue.Index, err)
				held = true // the cursor stays before it for the next run, everybody else's changes still go out
			}
			if cursor := min(after, now); !held && cursor > ex.s.LocalCursor { // an imported time may be ahead of this clock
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

const goneHash = "gone" // never matches, so an import that sees the issue again takes GitHub's version

// giveUp stops sending to an issue that is no longer there, so it is reported once and does not hold up the rest
func (ex *exporter) giveUp(ctx context.Context, issue *issues_model.Issue) error {
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemIssue, issue.ID)
	if err != nil || item == nil {
		return err
	}
	item.Hash = goneHash
	return repo_model.UpdateGitHubSyncItem(ctx, item)
}

// as returns who writes for a person here. While people work through GitHub that is only ever themselves.
func (ex *exporter) as(ctx context.Context, userID int64) (*sender, error) {
	if from := ex.senders[userID]; from != nil {
		return from, nil
	}
	from := &sender{client: ex.client}
	account, err := repo_model.GetUsableGitHubAccount(ctx, userID)
	switch {
	case err == nil:
		if from.client, err = accountClient(account); err != nil {
			return nil, err
		}
		from.account = account
	case !errors.Is(err, util.ErrPermissionDenied):
		return nil, err
	case ex.s.Mode == repo_model.GitHubSyncWork:
		_, user, err := user_model.GetPossibleUserByID(ctx, userID)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s has no working GitHub account linked", user.Name)
	}
	ex.senders[userID] = from
	return from, nil
}

// sent turns the answer to a write into an error. What is wrong with one person's token must not stop anybody else.
// Pending records of what GitHub refused are dropped, nothing there will ever match them.
func (ex *exporter) sent(ctx context.Context, from *sender, err error, records ...*repo_model.GitHubSyncItem) error {
	if err != nil && refusedOutright(err) {
		for _, item := range records {
			if item.RemoteID == 0 {
				if err := repo_model.DeleteGitHubSyncItem(ctx, item); err != nil {
					return err
				}
			}
		}
	}
	err = classify(err)
	if err == nil || from.account == nil || ctx.Err() != nil || errors.Is(err, errGone) {
		return err
	}
	if errors.Is(err, ErrTokenRejected) {
		delete(ex.senders, from.account.UserID)
		if err := repo_model.RejectGitHubAccount(ctx, from.account); err != nil {
			return err
		}
	}
	return fmt.Errorf("as %s: %s", from.account.Login, err.Error())
}

// deletedThere says whether an edit was refused because the comment no longer exists on GitHub. A 404 can also mean that
// this person may not see the repository, so the project's token looks.
func deletedThere(err error, look func() error) bool {
	return errors.Is(classify(err), ErrNotFound) && errors.Is(classify(look()), ErrNotFound)
}

func (ex *exporter) writesAsSelf(ctx context.Context, posterID int64) (bool, error) {
	if ex.s.Mode == repo_model.GitHubSyncWork || posterID == ex.self {
		return true, nil
	}
	account, err := repo_model.GetGitHubAccount(ctx, posterID)
	return account != nil && !account.Rejected, err
}

// attribution names who wrote it here, unless it appears on GitHub under their own account
func (ex *exporter) attribution(ctx context.Context, verb string, posterID int64, agentKind string, targetID int64) (string, error) {
	agent, err := branchroom_model.GetAgentAction(ctx, agentKind, targetID)
	if err != nil {
		return "", err
	}
	if agent == nil {
		if own, err := ex.writesAsSelf(ctx, posterID); err != nil || own {
			return "", err
		}
	}
	_, poster, err := user_model.GetPossibleUserByID(ctx, posterID)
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
	if item != nil && item.Hash == goneHash {
		return nil
	}
	hash := textOf(issue).hash()
	if item == nil || item.RemoteID == 0 {
		if ex.s.Mode == repo_model.GitHubSyncWork {
			return nil // opened here before, GitHub would give it another number
		}
		if issue.OriginalAuthorID != 0 && item == nil {
			return nil // it came from another forge and is not this side's to publish
		}
		if item, err = ex.createIssue(ctx, issue, item, hash); errors.Is(err, errSkipped) {
			return nil
		} else if err != nil {
			return err
		}
	} else if !textOf(issue).matches(item.Hash) {
		if err := ex.updateIssue(ctx, issue, item, hash); err != nil {
			return err
		}
	}
	var failed []error
	note := func(err error) error {
		if err != nil && !isFatal(err) {
			failed = append(failed, err)
			return nil
		}
		return err
	}
	if err := ex.exportComments(ctx, issue, item, note); err != nil {
		return err
	}
	if issue.IsPull {
		if err := ex.exportReviews(ctx, issue, item, note); err != nil {
			return err
		}
	}
	return errors.Join(failed...)
}

// updateIssue sends each changed part as the person who changed it
func (ex *exporter) updateIssue(ctx context.Context, issue *issues_model.Issue, item *repo_model.GitHubSyncItem, hash string) error {
	gi, _, err := ex.client.Issues.Get(ctx, ex.s.Owner, ex.s.Name, int(item.RemoteID))
	if err = classify(err); errors.Is(err, ErrNotFound) {
		return errGone // the repository itself was there a moment ago
	} else if err != nil {
		return err
	}
	text, _, _ := splitMarker(ex.s, gi.GetBody())
	here, there := textOf(issue), issueText{title: util.TruncateRunes(gi.GetTitle(), 255), body: text, closed: gi.GetState() == "closed"}
	// a locally closed issue is created open on GitHub until the second request succeeds
	closing := !item.FromGitHub && here.closed && !there.closed && here.title == there.title && here.body == there.body
	if issue.UpdatedUnix < item.CreatedUnix && !closing {
		if !there.matches(item.Hash) {
			return errRestored
		}
		return applyIssue(ctx, item, issue, gi, there, false)
	}
	local, remote, agreed := here.hashes(), there.hashes(), agreedHashes(item.Hash, here, there)
	// a part that is the same here as before is GitHub's to change, the import brings it
	changed := func(local, remote, agreed string) bool { return local != agreed && local != remote }
	patch := func(actorID int64, req github.UpdateIssueRequest) error {
		from, err := ex.as(ctx, actorID)
		if err != nil {
			return err
		}
		_, _, err = from.client.Issues.Update(ctx, ex.s.Owner, ex.s.Name, int(item.RemoteID), req)
		return ex.sent(ctx, from, err)
	}
	if changed(local.title, remote.title, agreed.title) {
		actorID, err := lastActor(ctx, issue, issues_model.CommentTypeChangeTitle)
		if err != nil {
			return err
		}
		if err := patch(actorID, github.UpdateIssueRequest{Title: &issue.Title}); err != nil {
			return err
		}
	}
	if changed(local.body, remote.body, agreed.body) {
		actorID, err := lastEditor(ctx, issue.ID, 0, issue.PosterID)
		if err != nil {
			return err
		}
		body := issue.Content
		if !item.FromGitHub {
			attribution, err := ex.attribution(ctx, "Written", issue.PosterID, "issue", issue.ID)
			if err != nil {
				return err
			}
			if body, err = withMarker(ctx, ex.s, repo_model.GitHubItemIssue, issue.ID, body, attribution); err != nil {
				return err
			}
		}
		if err := patch(actorID, github.UpdateIssueRequest{Body: &body}); err != nil {
			return err
		}
	}
	if state := map[bool]string{false: "open", true: "closed"}[issue.IsClosed]; changed(local.state, remote.state, agreed.state) {
		if issue.IsPull && ex.s.Mode == repo_model.GitHubSyncWork {
			if err := issue.LoadPullRequest(ctx); err != nil {
				return err
			}
			if issue.PullRequest.HasMerged { // merged here before the switch back, a person decides what becomes of it there
				item.Hash = hash
				return repo_model.UpdateGitHubSyncItem(ctx, item)
			}
		}
		actorID, err := lastActor(ctx, issue, issues_model.CommentTypeClose, issues_model.CommentTypeReopen)
		if err != nil {
			return err
		}
		if err := patch(actorID, github.UpdateIssueRequest{State: &state}); err != nil {
			return err
		}
	}
	item.Hash = hash // not RemoteUpdated, a comment made on GitHub since the import would be skipped
	return repo_model.UpdateGitHubSyncItem(ctx, item)
}

func lastActor(ctx context.Context, issue *issues_model.Issue, types ...issues_model.CommentType) (int64, error) {
	actorID := issue.PosterID
	_, err := db.GetEngine(ctx).Table("comment").Where("issue_id = ?", issue.ID).In("type", types).OrderBy("id DESC").Cols("poster_id").Get(&actorID)
	return actorID, err
}

func lastEditor(ctx context.Context, issueID, commentID, authorID int64) (int64, error) {
	_, err := db.GetEngine(ctx).Table("issue_content_history").Where("issue_id = ? AND comment_id = ?", issueID, commentID).OrderBy("id DESC").Cols("poster_id").Get(&authorID)
	return authorID, err
}

// pending records a write before it is sent, so a crash can never leave a GitHub item without a local record
func pending(ctx context.Context, item *repo_model.GitHubSyncItem, repoID int64, kind string, localID int64, hash string) (*repo_model.GitHubSyncItem, error) {
	if item != nil {
		if item.RemoteID == 0 && item.Hash != hash {
			item.Hash = hash
			return item, repo_model.UpdateGitHubSyncItem(ctx, item)
		}
		return item, nil
	}
	item = &repo_model.GitHubSyncItem{RepoID: repoID, Kind: kind, LocalID: localID, Hash: hash}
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
	from, err := ex.as(ctx, issue.PosterID)
	if err != nil {
		return nil, err
	}
	body, err := withMarker(ctx, ex.s, repo_model.GitHubItemIssue, issue.ID, issue.Content, attribution)
	if err != nil {
		return nil, err
	}
	opened := issueText{title: issue.Title, body: issue.Content}.hash()
	if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemIssue, issue.ID, opened); err != nil {
		return nil, err
	}
	var number int
	var updated timeutil.TimeStamp
	if pr != nil {
		gp, _, err := from.client.PullRequests.Create(ctx, ex.s.Owner, ex.s.Name, github.CreatePullRequest{Title: &issue.Title, Head: pr.HeadBranch, Base: pr.BaseBranch, Body: &body})
		if err := ex.sent(ctx, from, err, item); err != nil {
			return nil, err
		}
		number, updated = gp.GetNumber(), timeutil.TimeStamp(gp.GetUpdatedAt().Unix())
	} else {
		gi, _, err := from.client.Issues.Create(ctx, ex.s.Owner, ex.s.Name, github.CreateIssueRequest{Title: issue.Title, Body: &body})
		if err := ex.sent(ctx, from, err, item); err != nil {
			return nil, err
		}
		number, updated = gi.GetNumber(), timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
	}
	item.RemoteID, item.Hash, item.RemoteUpdated = int64(number), opened, updated
	if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
		return nil, err
	}
	if issue.IsClosed {
		state := "closed"
		if _, _, err := from.client.Issues.Update(ctx, ex.s.Owner, ex.s.Name, number, github.UpdateIssueRequest{State: &state}); err != nil {
			return nil, ex.sent(ctx, from, err)
		}
		item.Hash = hash
		return item, repo_model.UpdateGitHubSyncItem(ctx, item)
	}
	return item, nil
}

func (ex *exporter) exportComments(ctx context.Context, issue *issues_model.Issue, parent *repo_model.GitHubSyncItem, note func(error) error) error {
	comments := make([]*issues_model.Comment, 0, 8)
	if err := db.GetEngine(ctx).Where("issue_id = ? AND type = ?", issue.ID, issues_model.CommentTypeComment).OrderBy("id").Find(&comments); err != nil {
		return err
	}
	for _, c := range comments {
		if err := note(ex.exportComment(ctx, c, parent)); err != nil {
			return err
		}
	}
	return nil
}

// staysHere says whether something was written before this side started to send, on an issue that is GitHub's
func (ex *exporter) staysHere(parent *repo_model.GitHubSyncItem, commentID int64) bool {
	return parent.FromGitHub && commentID <= ex.s.ExportAfter
}

func (ex *exporter) exportComment(ctx context.Context, c *issues_model.Comment, parent *repo_model.GitHubSyncItem) error {
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemComment, c.ID)
	if err != nil {
		return err
	}
	if item == nil {
		// a line comment imported from GitHub is a plain comment here, mapped under its own kind
		if code, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemCode, c.ID); err != nil || code != nil {
			return err
		}
		if ex.staysHere(parent, c.ID) {
			return nil
		}
	}
	hash := contentHash(c.Content)
	if item != nil && item.RemoteID != 0 {
		if item.Hash == hash {
			return nil
		}
		if c.UpdatedUnix < item.CreatedUnix {
			gc, _, err := ex.client.Issues.GetComment(ctx, ex.s.Owner, ex.s.Name, item.RemoteID)
			if err != nil {
				return classify(err)
			}
			return ex.restoreComment(ctx, item, c, gc.GetBody())
		}
	}
	if c.OriginalAuthorID != 0 && (item == nil || item.RemoteID == 0) {
		return nil
	}
	if strings.TrimSpace(c.Content) == "" {
		return nil // only attachments, GitHub takes no empty comment
	}
	body := c.Content
	if item == nil || !item.FromGitHub {
		attribution, err := ex.attribution(ctx, "Written", c.PosterID, "comment", c.ID)
		if err != nil {
			return err
		}
		if body, err = withMarker(ctx, ex.s, repo_model.GitHubItemComment, c.ID, body, attribution); err != nil {
			return err
		}
	}
	authorID := c.PosterID
	if item != nil && item.RemoteID != 0 {
		if authorID, err = lastEditor(ctx, c.IssueID, c.ID, c.PosterID); err != nil {
			return err
		}
	}
	from, err := ex.as(ctx, authorID)
	if err != nil {
		return err
	}
	var gc *github.IssueComment
	if item != nil && item.RemoteID != 0 {
		gc, _, err = from.client.Issues.UpdateComment(ctx, ex.s.Owner, ex.s.Name, item.RemoteID, github.IssueCommentRequest{Body: body})
		if deletedThere(err, func() error {
			_, _, err := ex.client.Issues.GetComment(ctx, ex.s.Owner, ex.s.Name, item.RemoteID)
			return err
		}) {
			item.Hash = hash
			return repo_model.UpdateGitHubSyncItem(ctx, item)
		}
	} else {
		if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemComment, c.ID, hash); err != nil {
			return err
		}
		gc, _, err = from.client.Issues.CreateComment(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), github.IssueCommentRequest{Body: body})
	}
	if err := ex.sent(ctx, from, err, item); err != nil {
		return err
	}
	item.RemoteID, item.Hash, item.RemoteUpdated = gc.GetID(), hash, timeutil.TimeStamp(gc.GetUpdatedAt().Unix())
	return repo_model.UpdateGitHubSyncItem(ctx, item)
}
