// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	mirror_service "gitea.dev/services/mirror"
	notify_service "gitea.dev/services/notify"

	"github.com/google/go-github/v93/github"
)

var (
	ErrInvalidRepository = util.NewInvalidArgumentErrorf("enter the GitHub repository as owner/name")
	ErrMirrorElsewhere   = util.NewInvalidArgumentErrorf("this mirror pulls from another repository")
	ErrNoPushAccess      = util.NewInvalidArgumentErrorf("the token can not push to the GitHub repository")
	ErrVisibility        = util.NewInvalidArgumentErrorf("the GitHub repository is public and this one is private")
	ErrBadSignature      = errors.New("the webhook signature does not match")
	ErrDisabled          = util.NewInvalidArgumentErrorf("mirrors are disabled on this site")
	ErrNoSecretKey       = util.NewInvalidArgumentErrorf("set [security].SECRET_KEY first, GitHub tokens are encrypted with it")
	ErrPushDisabled      = util.NewInvalidArgumentErrorf("pushing to other sites is disabled on this site")
)

// allowed applies the site's mirror settings, which govern every copy to or from another site
func allowed(mode repo_model.GitHubSyncMode) error {
	if !setting.Mirror.Enabled {
		return ErrDisabled
	}
	if mode.WritesCode() && setting.Mirror.DisableNewPush {
		return ErrPushDisabled
	}
	return nil
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

var syncQueue *queue.WorkerPoolQueue[int64]

func Init(ctx context.Context) error {
	syncQueue = queue.CreateUniqueQueue(ctx, "github_sync", func(repoIDs ...int64) []int64 {
		for _, id := range repoIDs {
			if err := Run(graceful.GetManager().ShutdownContext(), id); err != nil {
				log.Error("GitHub sync of repository %d: %v", id, err)
			}
		}
		return nil
	})
	if syncQueue == nil {
		return errors.New("unable to create the github_sync queue")
	}
	go graceful.GetManager().RunWithCancel(syncQueue)
	notify_service.RegisterNotifier(&notifier{})
	return nil
}

// RequestSync coalesces with a sync already waiting for the same repository
func RequestSync(repoID int64) {
	if syncQueue == nil {
		return
	}
	if err := syncQueue.Push(repoID); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Error("GitHub sync queue: %v", err)
	}
}

// Update is the polling fallback for webhooks that never arrived
func Update(ctx context.Context) error {
	syncs, err := repo_model.FindGitHubSyncsDue(ctx, timeutil.TimeStampNow())
	if err != nil {
		return err
	}
	for _, s := range syncs {
		RequestSync(s.RepoID)
	}
	return nil
}

func lockKey(repoID int64) string { return fmt.Sprintf("github_sync_%d", repoID) }

// Run brings both sides up to date once and records how that went
func Run(ctx context.Context, repoID int64) error {
	release, err := globallock.Lock(ctx, lockKey(repoID))
	if err != nil {
		return err
	}
	again, err := func() (bool, error) {
		defer release()
		return runLocked(ctx, repoID)
	}()
	if again {
		RequestSync(repoID)
	}
	return err
}

// runLocked reports whether something on GitHub moved while it ran, so that another run has to follow
func runLocked(ctx context.Context, repoID int64) (again bool, err error) {
	s, err := repo_model.GetGitHubSync(ctx, repoID)
	if err != nil || !s.Connected() || s.PausedUntil > timeutil.TimeStampNow() {
		return false, err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil || repo.IsArchived {
		return false, err
	}
	var problems []string
	runErr := allowed(s.Mode)
	if runErr == nil {
		problems, runErr = run(ctx, s, repo, &again)
	}
	if until, paused := pausedUntil(runErr); paused {
		s.PausedUntil = until
	}
	s.LastError = strings.Join(problems, "\n")
	if runErr != nil {
		s.LastError = strings.TrimSpace(runErr.Error() + "\n" + s.LastError)
	}
	if s.LastError != "" {
		s.LastErrorUnix = timeutil.TimeStampNow()
	} else {
		s.LastSyncUnix = timeutil.TimeStampNow()
	}
	if errors.Is(runErr, context.Canceled) {
		return false, runErr
	}
	return again, repo_model.UpdateGitHubSyncCols(ctx, s, "last_commit", "last_sync_unix", "last_error", "last_error_unix", "paused_until")
}

func run(ctx context.Context, s *repo_model.GitHubSync, repo *repo_model.Repository, again *bool) ([]string, error) {
	client, err := clientFor(s)
	if err != nil {
		return nil, err
	}
	gh, err := remoteRepo(ctx, client, s)
	if err != nil {
		return nil, err
	}
	var problems []string
	if repo.IsMirror {
		// the mirror pulls Git exactly as it did before sync was connected
		if !mirror_service.SyncPullMirror(ctx, repo.ID) {
			problems = append(problems, "The mirror could not pull from GitHub, the repository notices say why")
		}
	} else {
		if err := checkWritable(s.Mode, repo, gh); err != nil {
			return nil, err
		}
		refProblems, err := syncRefs(ctx, s, repo, s.Mode.WritesCode())
		problems = append(problems, refProblems...)
		if err != nil {
			return problems, err
		}
	}
	if head, err := git.GetBranchCommitID(ctx, repo, repo.DefaultBranch); err == nil {
		s.LastCommit = head
	}

	people, err := newPeople(ctx)
	if err != nil {
		return problems, err
	}
	im := &importer{s: s, repo: repo, client: client, people: people, again: again}
	if err := im.settleMerges(ctx); err != nil {
		return problems, err
	}
	err = im.run(ctx)
	if err == nil {
		err = im.importChecks(ctx)
	}
	if im.changed {
		if recalcErr := recalculate(ctx, repo.ID); recalcErr != nil && err == nil {
			err = recalcErr
		}
	}
	problems = append(problems, im.problems...)
	// a pending write is only sent again once the import has read everything that may already hold it
	if err != nil || im.stopped || !s.Mode.WritesDiscussions() {
		return problems, err
	}
	ex := &exporter{s: s, repo: repo, client: client, people: people, senders: map[int64]*sender{}}
	err = ex.run(ctx)
	return append(problems, ex.problems...), err
}

// recalculate brings the next issue number and the open and closed counts in line with what was imported
func recalculate(ctx context.Context, repoID int64) error {
	if err := issues_model.RecalculateIssueIndexForRepo(ctx, repoID); err != nil {
		return err
	}
	for _, isPull := range []bool{false, true} {
		for _, isClosed := range []bool{false, true} {
			if err := repo_model.UpdateRepoIssueNumbers(ctx, repoID, isPull, isClosed); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkWritable keeps every rule that applies to a push from here, at the moment of each sync
func checkWritable(mode repo_model.GitHubSyncMode, repo *repo_model.Repository, gh *github.Repository) error {
	if (mode.WritesCode() || mode.WritesDiscussions()) && repo.IsPrivate && !gh.GetPrivate() {
		return ErrVisibility // also covers PRIVATE_ONLY, where every repository is private
	}
	if mode.WritesCode() && !gh.GetPermissions().GetPush() {
		return ErrNoPushAccess
	}
	return nil
}

func parseName(full string) (owner, name string, err error) {
	owner, name, ok := strings.Cut(strings.TrimSuffix(strings.TrimSpace(full), ".git"), "/")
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

// Connect links repo to a GitHub repository and returns the webhook secret, which is shown once
func Connect(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opts ConnectOptions) (string, error) {
	secret, err := connect(ctx, doer, repo, opts)
	if err == nil {
		RequestSync(repo.ID) // after the lock is released, a queue may run it right away
	}
	return secret, err
}

func connect(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opts ConnectOptions) (string, error) {
	release, err := globallock.Lock(ctx, lockKey(repo.ID))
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
	if err := checkWritable(opts.Mode, repo, gh); err != nil {
		return "", err
	}
	webhookSecret := util.CryptoRandomString(32)
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return "", err
	}
	if s == nil {
		s = &repo_model.GitHubSync{RepoID: repo.ID}
	}
	if !strings.EqualFold(s.FullName(), owner+"/"+name) {
		// another GitHub repository shares no items with the one before
		if err := repo_model.ResetGitHubSyncState(ctx, repo.ID); err != nil {
			return "", err
		}
		s.Marker, s.Cursor, s.LocalCursor, s.Imported = strings.ToLower(util.CryptoRandomString(12)), 0, 0, false
	}
	if err := checkNoOpenMerge(ctx, repo.ID); err != nil {
		return "", err
	}
	if err := startExport(ctx, s, opts.Mode); err != nil {
		return "", err
	}
	s.Owner, s.Name, s.Mode, s.ConnectedByID = owner, name, opts.Mode, doer.ID
	s.LastError, s.LastErrorUnix, s.PausedUntil = "", 0, 0
	if s.Token, err = encrypt(opts.Token); err != nil {
		return "", err
	}
	if s.WebhookSecret, err = encrypt(webhookSecret); err != nil {
		return "", err
	}
	if s.ID == 0 {
		err = repo_model.InsertGitHubSync(ctx, s)
	} else {
		err = repo_model.UpdateGitHubSyncCols(ctx, s, "owner", "name", "mode", "connected_by_id", "token", "webhook_secret", "marker", "cursor", "local_cursor", "imported", "export_after", "last_error", "last_error_unix", "paused_until")
	}
	if err != nil {
		return "", err
	}
	if err := applyMode(ctx, repo, opts.Mode); err != nil {
		return "", err
	}
	audit.Record(ctx, audit_model.RepositoryGitHubSyncConnect, repo, "github_repository", owner+"/"+name, "mode", string(opts.Mode))
	return webhookSecret, nil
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

// eachChanged finds GitHub's issues and comments that were changed here since both sides last agreed on them.
// The issue is nil for a comment.
func eachChanged(ctx context.Context, repoID int64, fn func(issue *issues_model.Issue, item *repo_model.GitHubSyncItem, hash string) error) error {
	const batch = 200
	for lastID := int64(0); ; {
		items := make([]*repo_model.GitHubSyncItem, 0, batch)
		if err := db.GetEngine(ctx).Where("repo_id = ? AND remote_id <> 0 AND from_git_hub = ? AND id > ?", repoID, true, lastID).
			In("kind", repo_model.GitHubItemIssue, repo_model.GitHubItemComment).OrderBy("id").Limit(batch).Find(&items); err != nil {
			return err
		}
		issueIDs, commentIDs := make([]int64, 0, len(items)), make([]int64, 0, len(items))
		for _, item := range items {
			if lastID = item.ID; item.Kind == repo_model.GitHubItemIssue {
				issueIDs = append(issueIDs, item.LocalID)
			} else {
				commentIDs = append(commentIDs, item.LocalID)
			}
		}
		issues, comments := make(map[int64]*issues_model.Issue, len(issueIDs)), make(map[int64]*issues_model.Comment, len(commentIDs))
		if err := db.GetEngine(ctx).In("id", issueIDs).Find(&issues); err != nil {
			return err
		}
		if err := db.GetEngine(ctx).In("id", commentIDs).Find(&comments); err != nil {
			return err
		}
		for _, item := range items {
			var hash string
			issue, comment := issues[item.LocalID], comments[item.LocalID]
			switch {
			case item.Kind == repo_model.GitHubItemIssue && issue != nil:
				hash = issueHash(issue.Title, issue.Content, issue.IsClosed)
			case item.Kind == repo_model.GitHubItemComment && comment != nil:
				issue, hash = nil, contentHash(comment.Content)
			default:
				continue // deleted here
			}
			if hash != item.Hash {
				if err := fn(issue, item, hash); err != nil {
					return err
				}
			}
		}
		if len(items) < batch {
			return nil
		}
	}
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
	release, err := globallock.Lock(ctx, lockKey(repo.ID))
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
	client, err := clientFor(s)
	if err != nil {
		return err
	}
	gh, err := remoteRepo(ctx, client, s)
	if err != nil {
		return err
	}
	if err := checkWritable(mode, repo, gh); err != nil {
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

// Disconnect stops syncing and forgets the credentials. Nothing on GitHub is changed and nothing here is removed,
// the item map stays so connecting the same GitHub repository again does not copy anything twice.
func Disconnect(ctx context.Context, repo *repo_model.Repository) error {
	release, err := globallock.Lock(ctx, lockKey(repo.ID))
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

// HandleWebhook only wakes the sync up, it never applies the payload, which may be a replay or arrive out of order
func HandleWebhook(ctx context.Context, repo *repo_model.Repository, event, signature string, payload []byte) error {
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !s.Connected() || s.WebhookSecret == "" {
		return ErrBadSignature
	}
	key, err := decrypt(s.WebhookSecret)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(payload)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(signature)) {
		return ErrBadSignature
	}
	if event != "ping" {
		RequestSync(repo.ID)
	}
	return nil
}
