// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	activities_model "gitea.dev/models/activities"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/references"
	"gitea.dev/modules/structs"
	"gitea.dev/services/auth/source/oauth2"

	"github.com/google/go-github/v93/github"
	"xorm.io/builder"
)

// people finds who here a GitHub account belongs to
type people struct {
	sources []int64 // sign-in sources that are GitHub itself
	known   map[int64]int64
}

func newPeople(ctx context.Context) (*people, error) {
	sources, err := db.Find[auth_model.Source](ctx, auth_model.FindSourcesOptions{LoginType: auth_model.OAuth2})
	if err != nil {
		return nil, err
	}
	p := &people{known: map[int64]int64{}}
	for _, source := range sources {
		cfg, ok := source.Cfg.(*oauth2.Source)
		if ok && cfg.Provider == structs.GithubService.Name() && signsInOnGitHub(cfg) {
			p.sources = append(p.sources, source.ID)
		}
	}
	return p, nil
}

// signsInOnGitHub is false for a GitHub Enterprise server, whose account ids mean other people
func signsInOnGitHub(cfg *oauth2.Source) bool {
	if cfg.CustomURLMapping == nil || cfg.CustomURLMapping.ProfileURL == "" {
		return true
	}
	u, err := url.Parse(cfg.CustomURLMapping.ProfileURL)
	return err == nil && strings.EqualFold(u.Host, "api.github.com")
}

// find returns zero for a GitHub account nobody here has claimed
func (p *people) find(ctx context.Context, remoteID int64) (int64, error) {
	if id, ok := p.known[remoteID]; ok || remoteID == 0 {
		return id, nil
	}
	account, err := repo_model.GetGitHubAccountByRemoteID(ctx, remoteID)
	if err != nil {
		return 0, err
	}
	var id int64
	if account != nil {
		id = account.UserID
	} else if len(p.sources) > 0 {
		if _, err := db.GetEngine(ctx).Table("external_login_user").Where("external_id = ?", strconv.FormatInt(remoteID, 10)).
			In("login_source_id", p.sources).Cols("user_id").Get(&id); err != nil {
			return 0, err
		}
	}
	p.known[remoteID] = id
	return id, nil
}

// author maps a GitHub account to its person here, otherwise it keeps GitHub's name
func (im *importer) author(ctx context.Context, u *github.User) (posterID int64, name string, externalID int64, err error) {
	if u == nil {
		return user_model.GhostUserID, "", 0, nil
	}
	id, err := im.people.find(ctx, u.GetID())
	if err != nil {
		return 0, "", 0, err
	}
	if id > 0 {
		return id, "", 0, nil
	}
	return user_model.GhostUserID, u.GetLogin(), u.GetID(), nil
}

// claimAuthors gives what was imported before its author linked a GitHub account to that person.
// Reviews stay GitHub's, so linking an account never makes an old approval count here.
func (im *importer) claimAuthors(ctx context.Context) error {
	posters := builder.NewCond().And(builder.Eq{"poster_id": user_model.GhostUserID})
	if im.repo.OriginalServiceType == structs.GithubService && strings.HasPrefix(im.repo.OriginalURL, GitBaseURL) {
		posters = builder.NewCond() // a migration gives everything to the person who started it
	}
	issues := builder.Select("id").From("issue").Where(builder.Eq{"repo_id": im.repo.ID})
	for table, cond := range map[string]builder.Cond{
		"issue":   builder.Eq{"repo_id": im.repo.ID},
		"comment": builder.In("issue_id", issues).And(builder.Eq{"type": issues_model.CommentTypeComment}),
	} {
		cond = cond.And(posters)
		var remoteIDs []int64
		if err := db.GetEngine(ctx).Table(table).Where(cond.And(builder.Neq{"original_author_id": 0})).Distinct("original_author_id").Find(&remoteIDs); err != nil {
			return err
		}
		for _, remoteID := range remoteIDs {
			id, err := im.people.find(ctx, remoteID)
			if err != nil {
				return err
			}
			if id == 0 {
				continue
			}
			if _, err := db.GetEngine(ctx).Table(table).Where(cond.And(builder.Eq{"original_author_id": remoteID})).
				Update(map[string]any{"poster_id": id, "original_author": "", "original_author_id": 0}); err != nil {
				return err
			}
		}
	}
	return nil
}

// importRequests keeps the review requests made on GitHub, and leaves the ones made here alone
func (im *importer) importRequests(ctx context.Context, issue *issues_model.Issue, pull *github.PullRequest) error {
	wanted := container.Set[int64]{}
	if pull.GetState() == "open" {
		for _, u := range pull.RequestedReviewers {
			id, err := im.people.find(ctx, u.GetID())
			if err != nil {
				return err
			}
			if id > 0 {
				wanted.Add(id)
			}
		}
	}
	issue.Repo = im.repo
	var requests []*issues_model.Review
	if err := db.GetEngine(ctx).Where("issue_id = ? AND type = ? AND reviewer_id > 0", issue.ID, issues_model.ReviewTypeRequest).Find(&requests); err != nil {
		return err
	}
	doer := user_model.NewGhostUser()
	for _, request := range requests {
		if wanted.Contains(request.ReviewerID) {
			wanted.Remove(request.ReviewerID)
			continue
		}
		item, err := repo_model.GetGitHubSyncItemByLocal(ctx, im.repo.ID, repo_model.GitHubItemRequest, request.ID)
		if err != nil {
			return err
		} else if item == nil {
			continue
		}
		_, reviewer, err := user_model.GetPossibleUserByID(ctx, request.ReviewerID)
		if err != nil {
			return err
		}
		if _, err := issues_model.RemoveReviewRequest(ctx, issue, reviewer, doer); err != nil {
			return err
		}
		if err := repo_model.DeleteGitHubSyncItem(ctx, item); err != nil {
			return err
		}
	}
	for reviewerID := range wanted {
		if err := im.addRequest(ctx, issue, reviewerID, doer); err != nil {
			return err
		}
	}
	return nil
}

func (im *importer) addRequest(ctx context.Context, issue *issues_model.Issue, reviewerID int64, doer *user_model.User) error {
	reviewer, err := user_model.GetUserByID(ctx, reviewerID)
	if err != nil {
		return err
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, im.repo, reviewer)
	if err != nil || !perm.CanRead(unit.TypePullRequests) {
		return err
	}
	unsent, err := db.GetEngine(ctx).Table("review").Where("issue_id = ? AND reviewer_id = ? AND original_author_id = 0", issue.ID, reviewerID).
		In("type", issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment).
		And("id NOT IN (SELECT local_id FROM branchroom_github_sync_item WHERE repo_id = ? AND kind = ? AND remote_id <> 0)", im.repo.ID, repo_model.GitHubItemReview).Exist()
	if err != nil || (unsent && im.s.Mode.WritesDiscussions()) {
		return err // GitHub drops the request once it has the review
	}
	comment, err := issues_model.AddReviewRequest(ctx, issue, reviewer, doer, false)
	if err != nil || comment == nil {
		return err
	}
	if err := repo_model.InsertGitHubSyncItem(ctx, &repo_model.GitHubSyncItem{RepoID: im.repo.ID, Kind: repo_model.GitHubItemRequest, LocalID: comment.Review.ID, RemoteID: reviewerID, FromGitHub: true}); err != nil {
		return err
	}
	return im.notify(ctx, issue, comment.ID, user_model.GhostUserID, "", reviewerID)
}

// notify fills the inbox only. Mail, webhooks and workflows do not run for what happened on GitHub.
func (im *importer) notify(ctx context.Context, issue *issues_model.Issue, commentID, authorID int64, text string, receivers ...int64) error {
	if im.first {
		return nil // everybody would be told about the whole history at once
	}
	if len(receivers) == 0 {
		mentioned, err := im.mentioned(ctx, text, authorID)
		if err != nil {
			return err
		}
		if err := issues_model.UpdateIssueUsersByMentions(ctx, issue.ID, mentioned); err != nil {
			return err
		}
		receivers = append(receivers, mentioned...)
		receivers = append(receivers, 0) // zero is everybody who watches or takes part
	}
	for _, receiver := range receivers {
		if _, err := activities_model.CreateOrUpdateIssueNotifications(ctx, issue.ID, commentID, authorID, receiver); err != nil {
			return err
		}
	}
	return nil
}

// mentioned reads @names as GitHub logins, which may belong to somebody else's name here
func (im *importer) mentioned(ctx context.Context, text string, authorID int64) ([]int64, error) {
	names := references.FindAllMentionsMarkdown(text)
	if len(names) == 0 {
		return nil, nil
	}
	for i := range names {
		names[i] = strings.ToLower(names[i])
	}
	accounts := make([]*repo_model.GitHubAccount, 0, len(names))
	if err := db.GetEngine(ctx).In("LOWER(login)", names).And("user_id <> ?", authorID).Find(&accounts); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(accounts))
	for _, account := range accounts {
		user, err := user_model.GetUserByID(ctx, account.UserID)
		if err != nil {
			return nil, err
		}
		if perm, err := access_model.GetIndividualUserRepoPermission(ctx, im.repo, user); err != nil {
			return nil, err
		} else if perm.CanReadIssuesOrPulls(true) || perm.CanReadIssuesOrPulls(false) {
			ids = append(ids, user.ID)
		}
	}
	return ids, nil
}
