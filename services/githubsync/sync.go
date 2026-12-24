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
	"regexp"
	"strings"
	"sync"
	"time"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	mirror_service "gitea.dev/services/mirror"
	notify_service "gitea.dev/services/notify"

	"golang.org/x/sync/errgroup"
)

var (
	ErrInvalidRepository = util.NewInvalidArgumentErrorf("enter the GitHub repository as owner/name")
	ErrMirrorElsewhere   = util.NewInvalidArgumentErrorf("this mirror pulls from another repository")
	ErrNoPushAccess      = util.NewInvalidArgumentErrorf("the token can not push to the GitHub repository")
	ErrVisibility        = util.NewInvalidArgumentErrorf("the GitHub repository is public and this one is not")
	ErrPublicHere        = util.NewInvalidArgumentErrorf("the GitHub repository is private and this one is public, so everybody could read what is copied. Make this one private first")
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
		var group errgroup.Group // a long import must not hold up the repositories that came with it
		group.SetLimit(4)
		for _, id := range repoIDs {
			group.Go(func() error {
				if err := runQueued(graceful.GetManager().ShutdownContext(), id); err != nil {
					log.Error("GitHub sync of repository %d: %v", id, err)
				}
				return nil
			})
		}
		_ = group.Wait()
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

var (
	running sync.Map // the cancel function of the sync that is running, by repository
	asked   sync.Map // repositories that were asked for while their sync ran
)

// Running says whether a sync of the repository is at work on this server
func Running(repoID int64) bool {
	_, ok := running.Load(repoID)
	return ok
}

// Unsent lists why something written on an issue here is not on GitHub yet
func Unsent(s *repo_model.GitHubSync, index int64) []string {
	var reasons []string
	for line := range strings.Lines(s.LastError) {
		if reason, ok := strings.CutPrefix(line, fmt.Sprintf("#%d: ", index)); ok {
			reasons = append(reasons, strings.TrimSpace(reason))
		}
	}
	return reasons
}

// lockForPerson stops a running sync, a person who changes the connection must not wait for a long import.
// Stopping is safe at any point and the next sync carries on from there.
func lockForPerson(ctx context.Context, repoID int64) (globallock.ReleaseFunc, error) {
	resume := func() {
		if _, more := asked.LoadAndDelete(repoID); more {
			RequestSync(repoID)
		}
	}
	for {
		if value, ok := running.Load(repoID); ok {
			if cancel, ok := value.(context.CancelFunc); ok {
				cancel()
			}
		}
		locked, release, err := globallock.TryLock(ctx, lockKey(repoID))
		if err != nil {
			return nil, err
		}
		if locked {
			return func() {
				release()
				resume()
			}, nil
		}
		select {
		case <-ctx.Done():
			resume()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// runQueued leaves a repository that is busy to whoever holds its lock, a long import would otherwise collect every worker of the queue
func runQueued(ctx context.Context, repoID int64) error {
	asked.Store(repoID, true)
	locked, release, err := globallock.TryLock(ctx, lockKey(repoID))
	if err != nil || !locked {
		return err
	}
	return runHolding(ctx, repoID, release)
}

// Run brings both sides up to date once and records how that went
func Run(ctx context.Context, repoID int64) error {
	release, err := globallock.Lock(ctx, lockKey(repoID))
	if err != nil {
		return err
	}
	return runHolding(ctx, repoID, release)
}

func runHolding(ctx context.Context, repoID int64, release globallock.ReleaseFunc) error {
	asked.Delete(repoID)
	again, stopped, err := func() (again, stopped bool, err error) {
		defer release()
		syncCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		running.Store(repoID, cancel)
		defer running.Delete(repoID)
		again, err = runLocked(syncCtx, repoID)
		if syncCtx.Err() != nil && ctx.Err() == nil {
			asked.Store(repoID, true) // whoever stopped it with lockForPerson asks for the rest afterwards
			return false, true, nil
		}
		return again, false, err
	}()
	if stopped {
		return nil
	}
	if _, more := asked.LoadAndDelete(repoID); again || more {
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
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return again, repo_model.UpdateGitHubSyncCols(ctx, s, "last_commit", "last_sync_unix", "last_error", "last_error_unix", "paused_until")
}

func run(ctx context.Context, s *repo_model.GitHubSync, repo *repo_model.Repository, again *bool) ([]string, error) {
	client, _, err := openRepo(ctx, s, repo, s.Mode)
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
	ex := &exporter{s: s, repo: repo, client: client, people: people, senders: map[int64]*sender{}, again: again}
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
			var same bool
			issue, comment := issues[item.LocalID], comments[item.LocalID]
			switch {
			case item.Kind == repo_model.GitHubItemIssue && issue != nil:
				text := textOf(issue)
				hash, same = text.hash(), text.matches(item.Hash)
			case item.Kind == repo_model.GitHubItemComment && comment != nil:
				issue, hash = nil, contentHash(comment.Content)
				same = hash == item.Hash
			default:
				continue // deleted here
			}
			if !same {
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
