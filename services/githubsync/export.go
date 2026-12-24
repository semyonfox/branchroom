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
	"gitea.dev/modules/git"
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
			if err := ex.exportIssue(ctx, issue); err != nil {
				if isFatal(err) {
					return err
				}
				ex.problem("#%d: %v", issue.Index, err)
				held = true // the cursor stays before it for the next run, everybody else's changes still go out
			}
			if cursor := min(issue.UpdatedUnix, now); !held && cursor > ex.s.LocalCursor { // an imported time may be ahead of this clock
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
func (ex *exporter) sent(ctx context.Context, from *sender, err error) error {
	err = classify(err)
	if err == nil || from.account == nil || ctx.Err() != nil {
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
	hash := issueHash(issue.Title, issue.Content, issue.IsClosed)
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
	} else if item.Hash != hash {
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
	if err != nil {
		return classify(err)
	}
	patch := func(actorID int64, req github.UpdateIssueRequest) error {
		from, err := ex.as(ctx, actorID)
		if err != nil {
			return err
		}
		_, _, err = from.client.Issues.Update(ctx, ex.s.Owner, ex.s.Name, int(item.RemoteID), req)
		return ex.sent(ctx, from, err)
	}
	if util.TruncateRunes(gi.GetTitle(), 255) != issue.Title {
		actorID, err := lastActor(ctx, issue, issues_model.CommentTypeChangeTitle)
		if err != nil {
			return err
		}
		if err := patch(actorID, github.UpdateIssueRequest{Title: &issue.Title}); err != nil {
			return err
		}
	}
	if text, _, _ := splitMarker(ex.s, gi.GetBody()); contentHash(text) != contentHash(issue.Content) {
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
			body = withMarker(ex.s, repo_model.GitHubItemIssue, issue.ID, body, attribution)
		}
		if err := patch(actorID, github.UpdateIssueRequest{Body: &body}); err != nil {
			return err
		}
	}
	if state := map[bool]string{false: "open", true: "closed"}[issue.IsClosed]; gi.GetState() != state {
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
	from, err := ex.as(ctx, issue.PosterID)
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
		gp, _, err := from.client.PullRequests.Create(ctx, ex.s.Owner, ex.s.Name, github.CreatePullRequest{Title: &issue.Title, Head: pr.HeadBranch, Base: pr.BaseBranch, Body: &body})
		if err := ex.sent(ctx, from, err); err != nil {
			return nil, err
		}
		number, updated = gp.GetNumber(), timeutil.TimeStamp(gp.GetUpdatedAt().Unix())
	} else {
		gi, _, err := from.client.Issues.Create(ctx, ex.s.Owner, ex.s.Name, github.CreateIssueRequest{Title: issue.Title, Body: &body})
		if err := ex.sent(ctx, from, err); err != nil {
			return nil, err
		}
		number, updated = gi.GetNumber(), timeutil.TimeStamp(gi.GetUpdatedAt().Unix())
	}
	item.RemoteID, item.Hash, item.RemoteUpdated = int64(number), issueHash(issue.Title, issue.Content, false), updated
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
	if item != nil && item.RemoteID != 0 && item.Hash == hash {
		return nil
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
		body = withMarker(ex.s, repo_model.GitHubItemComment, c.ID, body, attribution)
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
	} else {
		if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemComment, c.ID); err != nil {
			return err
		}
		gc, _, err = from.client.Issues.CreateComment(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), github.IssueCommentRequest{Body: body})
	}
	if err := ex.sent(ctx, from, err); err != nil {
		return err
	}
	item.RemoteID, item.Hash, item.RemoteUpdated = gc.GetID(), hash, timeutil.TimeStamp(gc.GetUpdatedAt().Unix())
	return repo_model.UpdateGitHubSyncItem(ctx, item)
}

func (ex *exporter) exportReviews(ctx context.Context, issue *issues_model.Issue, parent *repo_model.GitHubSyncItem, note func(error) error) error {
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
		lines := make([]*issues_model.Comment, 0, 4)
		if err := db.GetEngine(ctx).Where("issue_id = ? AND review_id = ? AND type = ?", issue.ID, r.ID, issues_model.CommentTypeCode).OrderBy("id").Find(&lines); err != nil {
			return err
		}
		if item == nil || item.RemoteID == 0 {
			err = ex.exportReview(ctx, r, lines, item, parent)
		} else { // GitHub keeps a submitted review's verdict
			err = ex.exportLines(ctx, lines, parent)
		}
		if err := note(err); err != nil {
			return err
		}
	}
	return nil
}

// exportReview sends a verdict as a verdict only from its author's own GitHub account and when no agent wrote it,
// anything else becomes a comment that says who decided what here
func (ex *exporter) exportReview(ctx context.Context, r *issues_model.Review, lines []*issues_model.Comment, item, parent *repo_model.GitHubSyncItem) error {
	var submitted int64
	if _, err := db.GetEngine(ctx).Table("comment").Where("issue_id = ? AND review_id = ? AND type = ?", r.IssueID, r.ID, issues_model.CommentTypeReview).OrderBy("id").Cols("id").Get(&submitted); err != nil {
		return err
	}
	if item == nil && ex.staysHere(parent, submitted) {
		return nil
	}
	if !git.IsStringValidObjectID(git.ObjectFormatFromName(ex.repo.ObjectFormatName), r.CommitID) {
		return errors.New("a review was not sent because the commit it is about is unknown, GitHub would count it for the newest one")
	}
	agent, err := branchroom_model.GetAgentAction(ctx, "review", r.ID)
	if err != nil {
		return err
	}
	own, err := ex.writesAsSelf(ctx, r.ReviewerID)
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
	if own && agent == nil && r.Type != issues_model.ReviewTypeComment {
		event = map[issues_model.ReviewType]string{issues_model.ReviewTypeApprove: "APPROVE", issues_model.ReviewTypeReject: "REQUEST_CHANGES"}[r.Type]
	}
	attribution, err := ex.attribution(ctx, verb, r.ReviewerID, "review", r.ID)
	if err != nil {
		return err
	}
	from, err := ex.as(ctx, r.ReviewerID)
	if err != nil {
		return err
	}
	body := withMarker(ex.s, repo_model.GitHubItemReview, r.ID, r.Content, attribution)
	req := &github.PullRequestReviewRequest{Body: &body, Event: &event, CommitID: &r.CommitID}
	for _, c := range lines {
		draft, err := ex.lineDraft(ctx, c)
		if err != nil {
			return err
		}
		req.Comments = append(req.Comments, draft)
	}
	if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemReview, r.ID); err != nil {
		return err
	}
	gr, _, err := from.client.PullRequests.CreateReview(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), req)
	if err := ex.sent(ctx, from, err); err != nil {
		return err
	}
	item.RemoteID, item.Hash = gr.GetID(), contentHash(r.Content)
	return repo_model.UpdateGitHubSyncItem(ctx, item)
}

func (ex *exporter) lineBody(ctx context.Context, c *issues_model.Comment) (string, error) {
	attribution, err := ex.attribution(ctx, "Written", c.PosterID, "comment", c.ID)
	if err != nil {
		return "", err
	}
	return withMarker(ex.s, repo_model.GitHubItemCode, c.ID, c.Content, attribution), nil
}

// lineDraft leaves a pending record, GitHub does not say which comments a review created and the next import adopts them
func (ex *exporter) lineDraft(ctx context.Context, c *issues_model.Comment) (*github.DraftReviewComment, error) {
	body, err := ex.lineBody(ctx, c)
	if err != nil {
		return nil, err
	}
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemCode, c.ID)
	if err != nil {
		return nil, err
	}
	if _, err := pending(ctx, item, ex.repo.ID, repo_model.GitHubItemCode, c.ID); err != nil {
		return nil, err
	}
	side := "RIGHT"
	if c.Line < 0 {
		side = "LEFT"
	}
	draft := &github.DraftReviewComment{Path: &c.TreePath, Body: &body, Side: &side, Line: new(int(c.UnsignedLine()))}
	if c.StartLine > 0 {
		draft.StartLine, draft.StartSide = new(int(c.StartLine)), &side
	}
	return draft, nil
}

// exportLines sends replies and edits made to line comments after their review was sent
func (ex *exporter) exportLines(ctx context.Context, lines []*issues_model.Comment, parent *repo_model.GitHubSyncItem) error {
	type thread struct {
		path string
		line int64
	}
	roots := map[thread]int64{}
	for _, c := range lines {
		item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemCode, c.ID)
		if err != nil {
			return err
		}
		key, hash := thread{c.TreePath, c.Line}, contentHash(c.Content)
		if item != nil && item.RemoteID != 0 {
			if roots[key] == 0 {
				roots[key] = item.RemoteID
			}
			if item.Hash == hash {
				continue
			}
		} else if roots[key] == 0 || ex.staysHere(parent, c.ID) {
			continue // the comment it answers is adopted by the next import, or it is not GitHub's
		}
		body, err := ex.lineBody(ctx, c)
		if err != nil {
			return err
		}
		authorID, err := lastEditor(ctx, c.IssueID, c.ID, c.PosterID)
		if err != nil {
			return err
		}
		from, err := ex.as(ctx, authorID)
		if err != nil {
			return err
		}
		var gc *github.PullRequestComment
		if item != nil && item.RemoteID != 0 {
			gc, _, err = from.client.PullRequests.UpdateComment(ctx, ex.s.Owner, ex.s.Name, item.RemoteID, github.UpdatePullRequestCommentRequest{Body: body})
		} else {
			if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemCode, c.ID); err != nil {
				return err
			}
			gc, _, err = from.client.PullRequests.CreateCommentInReplyTo(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), body, roots[key])
		}
		if err := ex.sent(ctx, from, err); err != nil {
			return err
		}
		item.RemoteID, item.Hash = gc.GetID(), hash
		if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}
