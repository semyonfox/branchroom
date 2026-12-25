// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"net/url"
	"path"
	"strings"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	mirror_service "gitea.dev/services/mirror"

	"github.com/google/go-github/v93/github"
)

// checkAllowed looks at each sync, either repository may have changed since they were connected
func checkAllowed(ctx context.Context, mode repo_model.GitHubSyncMode, repo *repo_model.Repository, gh *github.Repository) error {
	if err := repo.LoadOwner(ctx); err != nil {
		return err
	}
	publicHere := !repo.IsPrivate && repo.Owner.Visibility.IsPublic() // never with PRIVATE_ONLY, where every repository is private
	if gh.GetPrivate() && publicHere {
		return ErrPublicHere
	}
	if (mode.WritesCode() || mode.WritesDiscussions()) && !gh.GetPrivate() && !publicHere {
		return ErrVisibility
	}
	if gh.GetArchived() && (mode.WritesCode() || mode.WritesDiscussions()) {
		return util.NewInvalidArgumentErrorf("the GitHub repository is archived, follow it read-only or unarchive it on GitHub")
	}
	if mode.WritesCode() && !gh.GetPermissions().GetPush() {
		return ErrNoPushAccess
	}
	return nil
}

func parseName(full string) (owner, name string, err error) {
	full = strings.TrimSpace(full)
	for _, prefix := range []string{GitBaseURL, "https://github.com/", "http://github.com/", "github.com/", "git@github.com:"} { // people paste the address
		full = strings.TrimPrefix(full, prefix)
	}
	owner, name, ok := strings.Cut(strings.TrimSuffix(strings.TrimSuffix(full, "/"), ".git"), "/")
	if !ok || !namePattern.MatchString(owner) || !namePattern.MatchString(name) || name == "." || name == ".." {
		return "", "", ErrInvalidRepository
	}
	return owner, name, nil
}

// mirrorsFrom says whether the pull mirror's source is this GitHub repository
func mirrorsFrom(ctx context.Context, repo *repo_model.Repository, owner, name string) (bool, error) {
	m, err := repo_model.GetMirrorByRepoID(ctx, repo.ID)
	if err != nil {
		return false, err
	}
	u, err := url.Parse(m.RemoteAddress)
	if err != nil {
		return false, nil
	}
	want, _ := url.Parse(GitBaseURL)
	got := strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/")
	return u.Host == want.Host && strings.EqualFold(got, strings.Trim(path.Join(want.Path, owner, name), "/")), nil
}

type ConnectOptions struct {
	Repository string // owner/name on GitHub
	Token      string
	Mode       repo_model.GitHubSyncMode
}

// Connect links repo to a GitHub repository and returns the webhook secret, which is shown once and empty when the old one still works
func Connect(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opts ConnectOptions) (string, error) {
	secret, err := connect(ctx, doer, repo, opts)
	if err == nil {
		RequestSync(repo.ID) // after the lock is released, a queue may run it right away
	}
	return secret, err
}

func connect(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opts ConnectOptions) (string, error) {
	opts.Token = strings.TrimSpace(opts.Token)
	release, err := lockForPerson(ctx, repo.ID)
	if err != nil {
		return "", err
	}
	defer release()
	return connectLocked(ctx, doer, repo, opts)
}

func connectLocked(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opts ConnectOptions) (string, error) {
	if err := allowed(opts.Mode); err != nil {
		return "", err
	}
	if !setting.HasSecretKey() {
		return "", ErrNoSecretKey
	}
	owner, name, err := parseName(opts.Repository)
	if err != nil {
		return "", err
	}
	if repo.IsMirror {
		if ok, err := mirrorsFrom(ctx, repo, owner, name); err != nil {
			return "", err
		} else if !ok {
			return "", ErrMirrorElsewhere
		}
	}
	client, err := newClient(opts.Token)
	if err != nil {
		return "", err
	}
	probe := &repo_model.GitHubSync{Owner: owner, Name: name}
	gh, err := remoteRepo(ctx, client, probe)
	if err != nil {
		return "", err
	}
	if owner, name, err = parseName(gh.GetFullName()); err != nil {
		return "", err
	}
	if err := checkAllowed(ctx, opts.Mode, repo, gh); err != nil {
		return "", err
	}
	if err := checkNoOpenMerge(ctx, repo.ID); err != nil {
		return "", err
	}
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return "", err
	}
	if s == nil {
		s = &repo_model.GitHubSync{RepoID: repo.ID}
	}
	sameRepo := s.RemoteID == gh.GetID() || s.RemoteID == 0 && strings.EqualFold(s.FullName(), owner+"/"+name)
	if !sameRepo {
		// another GitHub repository shares no items with the one before
		if err := repo_model.ResetGitHubSyncState(ctx, repo.ID); err != nil {
			return "", err
		}
		if err := repo_model.ForgetGitHubPulls(ctx, repo.ID); err != nil {
			return "", err
		}
		s.Marker, s.Cursor, s.LocalCursor, s.Imported = strings.ToLower(util.CryptoRandomString(12)), 0, 0, false
	}
	if err := startExport(ctx, s, opts.Mode); err != nil {
		return "", err
	}
	s.Owner, s.Name, s.RemoteID, s.Mode, s.ConnectedByID = owner, name, gh.GetID(), opts.Mode, doer.ID
	s.LastError, s.LastErrorUnix, s.PausedUntil = "", 0, 0
	if s.Token, err = encrypt(opts.Token); err != nil {
		return "", err
	}
	var newSecret string
	if !sameRepo || s.WebhookSecret == "" { // a new token alone leaves the webhook on GitHub working
		newSecret = util.CryptoRandomString(32)
		if s.WebhookSecret, err = encrypt(newSecret); err != nil {
			return "", err
		}
	}
	if s.ID == 0 {
		err = repo_model.InsertGitHubSync(ctx, s)
	} else {
		err = repo_model.UpdateGitHubSyncCols(ctx, s, "owner", "name", "remote_id", "mode", "connected_by_id", "token", "webhook_secret", "marker", "cursor", "local_cursor", "imported", "export_after", "last_error", "last_error_unix", "paused_until")
	}
	if err != nil {
		return "", err
	}
	if err := applyMode(ctx, repo, opts.Mode); err != nil {
		return "", err
	}
	audit.Record(ctx, audit_model.RepositoryGitHubSyncConnect, repo, "github_repository", owner+"/"+name, "mode", string(opts.Mode))
	return newSecret, nil
}

// startExport keeps what was written here before out of GitHub, unless this side was already sending
func startExport(ctx context.Context, s *repo_model.GitHubSync, mode repo_model.GitHubSyncMode) error {
	if !mode.WritesDiscussions() || s.Mode.WritesDiscussions() {
		return nil
	}
	if _, err := db.GetEngine(ctx).Table("comment").Select("COALESCE(MAX(id), 0)").Get(&s.ExportAfter); err != nil {
		return err
	}
	return eachChanged(ctx, s.RepoID, func(_ *issues_model.Issue, item *repo_model.GitHubSyncItem, hash string) error {
		item.Hash = hash
		return repo_model.UpdateGitHubSyncItem(ctx, item)
	})
}

// applyMode turns a followed mirror into a regular repository once something is written to GitHub
func applyMode(ctx context.Context, repo *repo_model.Repository, mode repo_model.GitHubSyncMode) error {
	if repo.IsMirror && (mode.WritesCode() || mode.WritesDiscussions()) { // a mirror has no pull request pages
		return mirror_service.ConvertToRegular(ctx, repo)
	}
	return nil
}

func SetMode(ctx context.Context, repo *repo_model.Repository, mode repo_model.GitHubSyncMode) error {
	if err := setMode(ctx, repo, mode); err != nil {
		return err
	}
	RequestSync(repo.ID)
	return nil
}

func setMode(ctx context.Context, repo *repo_model.Repository, mode repo_model.GitHubSyncMode) error {
	release, err := lockForPerson(ctx, repo.ID)
	if err != nil {
		return err
	}
	defer release()
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !s.Connected() {
		return util.ErrNotExist
	}
	if err := allowed(mode); err != nil {
		return err
	}
	if err := checkNoOpenMerge(ctx, repo.ID); err != nil {
		return err
	}
	if _, _, err := openRepo(ctx, s, repo, mode); err != nil {
		return err
	}
	if err := startExport(ctx, s, mode); err != nil {
		return err
	}
	s.Mode = mode
	if err := repo_model.UpdateGitHubSyncCols(ctx, s, "mode", "export_after"); err != nil {
		return err
	}
	audit.Record(ctx, audit_model.RepositoryGitHubSyncMode, repo, "mode", string(mode))
	return applyMode(ctx, repo, mode)
}

// DropLocal lets GitHub's version replace a stopped branch at the next sync. The commits that are only here are lost.
func DropLocal(ctx context.Context, repo *repo_model.Repository, refName, localSHA string) error {
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !s.Connected() || s.Mode.WritesCode() {
		return util.NewInvalidArgumentErrorf("GitHub is not in charge of the branches here")
	}
	agreed, err := repo_model.AgreeGitHubSyncRef(ctx, repo.ID, refName, localSHA)
	if err != nil {
		return err
	}
	if !agreed {
		return util.NewInvalidArgumentErrorf("the branch has changed since this page was opened")
	}
	audit.Record(ctx, audit_model.RepositoryGitHubSyncDropLocal, repo, "branch", git.RefName(refName).ShortName(), "commit", localSHA)
	RequestSync(repo.ID)
	return nil
}

// Disconnect stops syncing and forgets the credentials. Nothing on GitHub is changed and nothing here is removed,
// the item map stays so connecting the same GitHub repository again does not copy anything twice.
func Disconnect(ctx context.Context, repo *repo_model.Repository) error {
	release, err := lockForPerson(ctx, repo.ID)
	if err != nil {
		return err
	}
	defer release()
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !s.Connected() {
		return nil
	}
	if err := disconnectLocked(ctx, s, repo); err != nil {
		return err
	}
	audit.Record(ctx, audit_model.RepositoryGitHubSyncDisconnect, repo)
	return nil
}

func disconnectLocked(ctx context.Context, s *repo_model.GitHubSync, repo *repo_model.Repository) error {
	if err := checkNoOpenMerge(ctx, repo.ID); err != nil {
		return err
	}
	if err := repo_model.ForgetGitHubPulls(ctx, repo.ID); err != nil {
		return err
	}
	s.Mode, s.Token, s.WebhookSecret, s.PausedUntil = repo_model.GitHubSyncOff, "", "", 0
	if err := repo_model.UpdateGitHubSyncCols(ctx, s, "mode", "token", "webhook_secret", "paused_until"); err != nil {
		return err
	}
	if repo.IsMirror {
		return mirror_service.ConvertToRegular(ctx, repo)
	}
	return nil
}
