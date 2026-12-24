// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/timeutil"

	"github.com/google/go-github/v93/github"
)

func reviewLines(ctx context.Context, r *issues_model.Review) ([]*issues_model.Comment, error) {
	lines := make([]*issues_model.Comment, 0, 4)
	err := db.GetEngine(ctx).Where("issue_id = ? AND review_id = ? AND type = ?", r.IssueID, r.ID, issues_model.CommentTypeCode).OrderBy("id").Find(&lines)
	return lines, err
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
		lines, err := reviewLines(ctx, r)
		if err != nil {
			return err
		}
		if item == nil || item.RemoteID == 0 {
			err = ex.exportReview(ctx, r, lines, item, parent)
		} else { // GitHub keeps a submitted review's verdict
			err = errors.Join(ex.updateReview(ctx, r, lines, item, parent), ex.exportLines(ctx, lines, parent))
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
	event, attribution, err := ex.reviewVerdict(ctx, r)
	if err != nil {
		return err
	}
	from, err := ex.as(ctx, r.ReviewerID)
	if err != nil {
		return err
	}
	if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemReview, r.ID, contentHash(r.Content)); err != nil {
		return err
	}
	records := []*repo_model.GitHubSyncItem{item}
	drafts, folded := make([]*github.DraftReviewComment, 0, len(lines)), make([]*issues_model.Comment, 0, len(lines))
	for _, c := range lines {
		if inDiff, err := ex.inGitHubDiff(ctx, r, c); err != nil {
			return err
		} else if !inDiff {
			folded = append(folded, c)
			continue
		}
		draft, record, err := ex.lineDraft(ctx, c)
		if err != nil {
			return err
		}
		drafts, records = append(drafts, draft), append(records, record)
	}
	body, err := withMarker(ctx, ex.s, repo_model.GitHubItemReview, r.ID, foldLines(r.Content, folded), attribution)
	if err != nil {
		return err
	}
	req := &github.PullRequestReviewRequest{Body: &body, Event: &event, CommitID: &r.CommitID, Comments: drafts}
	gr, resp, err := from.client.PullRequests.CreateReview(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), req)
	if err != nil && resp != nil && resp.StatusCode == http.StatusUnprocessableEntity && len(drafts) > 0 {
		// GitHub refuses the whole review for one line it can't place, the verdict must not get lost over that
		for _, record := range records[1:] {
			if err := repo_model.DeleteGitHubSyncItem(ctx, record); err != nil {
				return err
			}
		}
		records = records[:1]
		if body, err = withMarker(ctx, ex.s, repo_model.GitHubItemReview, r.ID, foldLines(r.Content, lines), attribution); err != nil {
			return err
		}
		req.Comments = nil
		gr, _, err = from.client.PullRequests.CreateReview(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), req)
	}
	if err := ex.sent(ctx, from, err, records...); err != nil {
		return err
	}
	*ex.again = true // GitHub may allow the merge now
	item.RemoteID = gr.GetID()
	return repo_model.UpdateGitHubSyncItem(ctx, item)
}

// inGitHubDiff says whether GitHub takes a comment on this line. Here people can also comment on what a pull request leaves unchanged.
func (ex *exporter) inGitHubDiff(ctx context.Context, r *issues_model.Review, c *issues_model.Comment) (bool, error) {
	pr, err := issues_model.GetPullRequestByIssueIDWithNoAttributes(ctx, r.IssueID)
	if err != nil {
		return false, err
	}
	gitRepo, err := git.OpenRepository(ctx, ex.repo)
	if err != nil {
		return false, err
	}
	defer gitRepo.Close()
	hunk, err := git.GetFileDiffCutAroundLine(ctx, gitRepo, pr.MergeBase, r.CommitID, c.TreePath, int64(c.UnsignedLine()), c.Line < 0, 1)
	if err != nil {
		return true, nil //nolint:nilerr // GitHub decides
	}
	return hunk != "", nil
}

// foldLines puts comments that GitHub has no line for into the text of their review
func foldLines(content string, lines []*issues_model.Comment) string {
	for _, c := range lines {
		content = strings.TrimSpace(content + "\n\n" + linePrefix(c.TreePath, int64(c.UnsignedLine())) + c.Content)
	}
	return content
}

// recover the summary only when removing folded lines in reverse order gives the recorded text
func reviewText(body string, lines []*issues_model.Comment, hash string) (string, bool) {
	if contentHash(body) == hash {
		return body, true
	}
	for _, line := range slices.Backward(lines) {
		suffix := foldLines("", []*issues_model.Comment{line})
		if rest, ok := strings.CutSuffix(strings.TrimSpace(body), suffix); ok {
			body = strings.TrimSpace(rest)
			if contentHash(body) == hash {
				return body, true
			}
		}
	}
	return "", false
}

// reviewEdited reads the time from the review's comment, an edit leaves the time of the review itself alone
func reviewEdited(ctx context.Context, r *issues_model.Review) (timeutil.TimeStamp, error) {
	edited := r.UpdatedUnix
	_, err := db.GetEngine(ctx).Table("comment").Where("issue_id = ? AND review_id = ? AND type = ?", r.IssueID, r.ID, issues_model.CommentTypeReview).OrderBy("id").Cols("updated_unix").Get(&edited)
	return edited, err
}

// updateReview sends an edit of a review's text, with the comments that went into it
func (ex *exporter) updateReview(ctx context.Context, r *issues_model.Review, lines []*issues_model.Comment, item, parent *repo_model.GitHubSyncItem) error {
	hash := contentHash(r.Content)
	if item.FromGitHub || item.Hash == hash {
		return nil
	}
	edited, err := reviewEdited(ctx, r)
	if err != nil {
		return err
	}
	if edited < item.CreatedUnix {
		gr, _, err := ex.client.PullRequests.GetReview(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), item.RemoteID)
		if err != nil {
			return classify(err)
		}
		body, _, _ := splitMarker(ex.s, gr.GetBody())
		body, matched := reviewText(body, lines, item.Hash)
		if !matched {
			return errRestored
		}
		return db.WithTx(ctx, func(ctx context.Context) error {
			return setReviewText(ctx, r.ID, body)
		})
	}
	_, attribution, err := ex.reviewVerdict(ctx, r)
	if err != nil {
		return err
	}
	var folded []*issues_model.Comment
	for _, c := range lines {
		if record, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemCode, c.ID); err != nil {
			return err
		} else if record == nil {
			folded = append(folded, c)
		}
	}
	from, err := ex.as(ctx, r.ReviewerID)
	if err != nil {
		return err
	}
	body, err := withMarker(ctx, ex.s, repo_model.GitHubItemReview, r.ID, foldLines(r.Content, folded), attribution)
	if err != nil {
		return err
	}
	_, _, err = from.client.PullRequests.UpdateReview(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), item.RemoteID, body)
	if err := ex.sent(ctx, from, err); err != nil {
		return err
	}
	item.Hash = hash
	return repo_model.UpdateGitHubSyncItem(ctx, item)
}

// reviewVerdict says how a review appears on GitHub, and who decided it when that is not its author there
func (ex *exporter) reviewVerdict(ctx context.Context, r *issues_model.Review) (event, attribution string, err error) {
	agent, err := branchroom_model.GetAgentAction(ctx, "review", r.ID)
	if err != nil {
		return "", "", err
	}
	own, err := ex.writesAsSelf(ctx, r.ReviewerID)
	if err != nil {
		return "", "", err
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
	attribution, err = ex.attribution(ctx, verb, r.ReviewerID, "review", r.ID)
	return event, attribution, err
}

func (ex *exporter) lineBody(ctx context.Context, c *issues_model.Comment) (string, error) {
	attribution, err := ex.attribution(ctx, "Written", c.PosterID, "comment", c.ID)
	if err != nil {
		return "", err
	}
	return withMarker(ctx, ex.s, repo_model.GitHubItemCode, c.ID, c.Content, attribution)
}

// lineDraft leaves a pending record, GitHub does not say which comments a review created and the next import adopts them
func (ex *exporter) lineDraft(ctx context.Context, c *issues_model.Comment) (*github.DraftReviewComment, *repo_model.GitHubSyncItem, error) {
	body, err := ex.lineBody(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, ex.repo.ID, repo_model.GitHubItemCode, c.ID)
	if err != nil {
		return nil, nil, err
	}
	if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemCode, c.ID, contentHash(c.Content)); err != nil {
		return nil, nil, err
	}
	side := "RIGHT"
	if c.Line < 0 {
		side = "LEFT"
	}
	draft := &github.DraftReviewComment{Path: &c.TreePath, Body: &body, Side: &side, Line: new(int(c.UnsignedLine()))}
	if c.StartLine > 0 {
		draft.StartLine, draft.StartSide = new(int(c.StartLine)), &side
	}
	return draft, item, nil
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
			if c.UpdatedUnix < item.CreatedUnix {
				gc, _, err := ex.client.PullRequests.GetComment(ctx, ex.s.Owner, ex.s.Name, item.RemoteID)
				if err != nil {
					return classify(err)
				}
				if err := ex.restoreComment(ctx, item, c, gc.GetBody()); err != nil {
					return err
				}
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
			if deletedThere(err, func() error {
				_, _, err := ex.client.PullRequests.GetComment(ctx, ex.s.Owner, ex.s.Name, item.RemoteID)
				return err
			}) {
				item.Hash = hash
				if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
					return err
				}
				continue
			}
		} else {
			if item, err = pending(ctx, item, ex.repo.ID, repo_model.GitHubItemCode, c.ID, hash); err != nil {
				return err
			}
			gc, _, err = from.client.PullRequests.CreateCommentInReplyTo(ctx, ex.s.Owner, ex.s.Name, int(parent.RemoteID), body, roots[key])
		}
		if err := ex.sent(ctx, from, err, item); err != nil {
			return err
		}
		item.RemoteID, item.Hash = gc.GetID(), hash
		if err := repo_model.UpdateGitHubSyncItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}
