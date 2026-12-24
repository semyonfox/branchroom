// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package health

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/fsinfo"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/auth/source/oauth2"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

const (
	diskWarnFree   = 5 * 1024 * 1024 * 1024
	diskBrokenFree = 1024 * 1024 * 1024

	// a runner's last contact is stored every 30 seconds, so this shows a dead one within a minute
	runnerSilence = 45 * time.Second
	jobWaitLimit  = 15 * time.Minute

	queueStallTime = 30 * time.Second
	queueSampleGap = time.Minute

	// the GitHub sync task runs every 10 minutes
	githubSyncLimit = 40 * time.Minute

	backupMaxAge  = 26 * time.Hour
	restoreMaxAge = 35 * 24 * time.Hour
	upgradeMaxAge = 8 * 24 * time.Hour
)

func checks() []check {
	return []check{
		{"database", checkDatabase},
		{"disk", checkDisks},
		{"queues", checkQueues},
		{"runners", checkRunners},
		{"jobs", checkJobs},
		{"cron", checkCron},
		{"github_sync", checkGitHubSync},
		{"mirrors", checkMirrors},
		{"sign_in", checkSignIn},
		{"backup", func(_ context.Context, locale translation.Locale) ([]Row, error) {
			return []Row{resultRow(locale, "backup", backupMaxAge)}, nil
		}},
		{"restore", func(_ context.Context, locale translation.Locale) ([]Row, error) {
			return []Row{resultRow(locale, "restore", restoreMaxAge)}, nil
		}},
		{"upgrade", checkUpgrade},
	}
}

func adminLink(path string) string { return setting.AppSubURL + "/-/admin" + path }

// someNames keeps a row readable when many things fail at once
func someNames(names []string) string {
	const limit = 3
	if len(names) <= limit {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:limit], ", ") + fmt.Sprintf(" +%d", len(names)-limit)
}

func checkDatabase(ctx context.Context, locale translation.Locale) ([]Row, error) {
	row := Row{Key: "database", State: OK}
	if _, err := db.GetEngine(ctx).Exec("SELECT 1"); err != nil {
		row.State, row.Fact, row.Next = Broken, locale.Tr("admin.health.database.failed", err.Error()), locale.Tr("admin.health.database.failed.next")
		return []Row{row}, nil
	}
	if !setting.Database.Type.IsSQLite3() {
		row.Fact = locale.Tr("admin.health.database.ok", setting.DatabaseTypeNames[string(setting.Database.Type)])
		return []Row{row}, nil
	}
	var mode string
	if _, err := db.GetEngine(ctx).SQL("PRAGMA journal_mode").Get(&mode); err != nil {
		return nil, err
	}
	fs, err := fsinfo.Of(setting.Database.Path)
	if err != nil && !errors.Is(err, errors.ErrUnsupported) {
		return nil, err
	}
	network := ""
	if fs != nil {
		network = fs.Network
	}
	setJournalMode(locale, &row, strings.ToUpper(mode), network)
	return []Row{row}, nil
}

func setJournalMode(locale translation.Locale, row *Row, mode, network string) {
	row.Fact = locale.Tr("admin.health.database.sqlite", mode)
	switch {
	case mode == "WAL" && network != "":
		row.State = Broken
		row.Fact = locale.Tr("admin.health.database.wal_network", network)
		row.Next = locale.Tr("admin.health.database.wal_network.next")
	case mode != "WAL" && network != "":
		row.State = Warn
		row.Fact = locale.Tr("admin.health.database.network", mode, network)
		row.Next = locale.Tr("admin.health.database.network.next")
	case mode != "WAL":
		row.Next = locale.Tr("admin.health.database.use_wal.next")
	}
}

func checkDisks(ctx context.Context, locale translation.Locale) ([]Row, error) {
	paths := []string{setting.AppDataPath, setting.RepoRootPath, setting.Log.RootPath, setting.Branchroom.RestrictedRepoRootPath}
	if setting.Database.Type.IsSQLite3() {
		paths = append(paths, filepath.Dir(setting.Database.Path))
	}
	for _, storage := range []*setting.Storage{setting.LFS.Storage, setting.Attachment.Storage, setting.Packages.Storage, setting.Actions.ArtifactStorage, setting.Actions.LogStorage} {
		if storage != nil && storage.Type == setting.LocalStorageType {
			paths = append(paths, storage.Path)
		}
	}
	rows, err := missingRepositories(ctx, locale)
	if err != nil {
		return nil, err
	}
	seen := map[uint64]bool{}
	for _, path := range paths {
		if path == "" {
			continue
		}
		info, err := fsinfo.Of(path)
		if errors.Is(err, errors.ErrUnsupported) {
			return []Row{{Key: "disk", State: Unknown, Fact: locale.Tr("admin.health.disk.unsupported")}}, nil
		} else if err != nil {
			rows = append(rows, Row{Key: "disk", State: Broken, Fact: locale.Tr("admin.health.disk.unreadable", path, err.Error()), Next: locale.Tr("admin.health.disk.unreadable.next")})
			continue
		}
		if seen[info.Device] {
			continue
		}
		seen[info.Device] = true
		rows = append(rows, diskRow(locale, path, info))
	}
	return rows, nil
}

// missingRepositories notices a disk that is not mounted, whose empty mount point still looks like a healthy folder
func missingRepositories(ctx context.Context, locale translation.Locale) ([]Row, error) {
	var repos []*repo_model.Repository
	if err := db.GetEngine(ctx).Where("status = ?", repo_model.RepositoryReady).Desc("updated_unix").Limit(3).Find(&repos); err != nil {
		return nil, err
	}
	for _, repo := range repos {
		if _, err := os.Stat(gitrepo.RepoLocalPath(repo.CodeStorageRepo())); !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if len(repos) == 0 {
		return nil, nil
	}
	return []Row{{Key: "disk", State: Broken, Fact: locale.Tr("admin.health.disk.no_repositories", setting.RepoRootPath), Next: locale.Tr("admin.health.disk.unreadable.next")}}, nil
}

func diskRow(locale translation.Locale, path string, info *fsinfo.Info) Row {
	row := Row{Key: "disk", State: OK, Fact: locale.Tr("admin.health.disk.free", util.FormatByteSize(int64(info.Free)), util.FormatByteSize(int64(info.Total)), path)}
	switch {
	case info.ReadOnly:
		row.State, row.Fact, row.Next = Broken, locale.Tr("admin.health.disk.read_only", path), locale.Tr("admin.health.disk.unreadable.next")
	case info.Free < diskBrokenFree:
		row.State, row.Next = Broken, locale.Tr("admin.health.disk.next")
	case info.Free < diskWarnFree:
		row.State, row.Next = Warn, locale.Tr("admin.health.disk.next")
	}
	return row
}

type queueSample struct {
	items       int
	since, seen time.Time
}

// queueWatch remembers since when a queue has not become shorter, which one look cannot tell
type queueWatch struct {
	mu      sync.Mutex
	samples map[string]queueSample
}

var queues = &queueWatch{samples: map[string]queueSample{}}

func (w *queueWatch) stalled(name string, items int, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	last, ok := w.samples[name]
	if !ok || items == 0 || items < last.items || now.Sub(last.seen) > queueSampleGap {
		last.since = now
	}
	last.items, last.seen = items, now
	w.samples[name] = last
	return items > 0 && now.Sub(last.since) >= queueStallTime
}

func checkQueues(ctx context.Context, locale translation.Locale) ([]Row, error) {
	var broken, stalled []string
	var brokenErr error
	waiting := 0
	now := time.Now()
	for _, q := range queue.GetManager().ManagedQueues() {
		probe, ok := q.(interface {
			Probe(ctx context.Context) (int, error)
		})
		if !ok {
			continue
		}
		items, err := probe.Probe(ctx)
		if err != nil {
			broken, brokenErr = append(broken, q.GetName()), err
			continue
		}
		waiting += items
		if queues.stalled(q.GetName(), items, now) {
			stalled = append(stalled, fmt.Sprintf("%s (%d)", q.GetName(), items))
		}
	}
	slices.Sort(broken)
	slices.Sort(stalled)
	row := Row{Key: "queues", State: OK, Fact: locale.TrN(waiting, "admin.health.queues.ok_1", "admin.health.queues.ok_n", waiting), Link: adminLink("/monitor/queue")}
	switch {
	case len(broken) > 0:
		row.State, row.Fact, row.Next = Broken, locale.Tr("admin.health.queues.broken", someNames(broken), brokenErr.Error()), locale.Tr("admin.health.queues.broken.next")
	case len(stalled) > 0:
		row.State, row.Fact, row.Next = Warn, locale.Tr("admin.health.queues.stalled", someNames(stalled)), locale.Tr("admin.health.queues.stalled.next")
	}
	return []Row{row}, nil
}

func checkRunners(ctx context.Context, locale translation.Locale) ([]Row, error) {
	if !setting.Actions.Enabled {
		return []Row{{Key: "runners", State: Off, Fact: locale.Tr("admin.health.runners.actions_off")}}, nil
	}
	runners, err := db.Find[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{IsDisabled: optional.Some(false)})
	if err != nil {
		return nil, err
	}
	return []Row{runnersRow(locale, runners, time.Now())}, nil
}

func runnersRow(locale translation.Locale, runners []*actions_model.ActionRunner, now time.Time) Row {
	row := Row{Key: "runners", Link: adminLink("/actions/runners")}
	online := 0
	var silent []string
	for _, runner := range runners {
		switch {
		case now.Sub(runner.LastOnline.AsTime()) <= runnerSilence:
			online++
		case !runner.Ephemeral: // a one-job runner is meant to go away
			silent = append(silent, runner.Name)
		}
	}
	slices.Sort(silent)
	switch {
	case online == 0 && len(silent) == 0:
		row.State, row.Fact, row.Next = Off, locale.Tr("admin.health.runners.none"), locale.Tr("admin.health.runners.none.next")
	case online == 0:
		row.State, row.Fact, row.Next = Broken, locale.Tr("admin.health.runners.all_silent", someNames(silent)), locale.Tr("admin.health.runners.silent.next")
	case len(silent) > 0:
		row.State, row.Fact, row.Next = Warn, locale.Tr("admin.health.runners.some_silent", online, someNames(silent)), locale.Tr("admin.health.runners.silent.next")
	default:
		row.State, row.Fact = OK, locale.Tr("admin.health.runners.ok", online)
	}
	return row
}

func checkJobs(ctx context.Context, locale translation.Locale) ([]Row, error) {
	if !setting.Actions.Enabled {
		return nil, nil
	}
	row := Row{Key: "jobs", State: OK, Fact: locale.Tr("admin.health.jobs.none"), Link: adminLink("/actions/job_queue")}
	jobs, total, err := actions_model.FindJobQueueJobs(ctx, actions_model.JobQueueOptions{Status: actions_model.StatusWaiting}, 1, 20)
	if err != nil {
		return nil, err
	}
	if total == 0 {
		return []Row{row}, nil
	}
	oldest := jobs[0].Updated
	for _, job := range jobs {
		oldest = min(oldest, job.Updated)
		repo, err := repo_model.GetRepositoryByID(ctx, job.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		runners, err := actions_service.FindRunnersForRepo(ctx, repo.ID, repo.OwnerID)
		if err != nil {
			return nil, err
		}
		if reason := runners.Describe(locale, job.RunsOnGroup, job.RunsOn, job.RunsOnDisplay(), true); reason != "" {
			row.State, row.Fact, row.Next = Broken, locale.Tr("admin.health.jobs.stuck", job.Name, repo.FullName(), reason), locale.Tr("admin.health.jobs.stuck.next")
			return []Row{row}, nil
		}
	}
	row.Fact = locale.Tr("admin.health.jobs.waiting", total, timeSince(oldest))
	if time.Since(oldest.AsTime()) > jobWaitLimit {
		row.State, row.Next = Warn, locale.Tr("admin.health.jobs.waiting.next")
	}
	return []Row{row}, nil
}

func checkCron(_ context.Context, locale translation.Locale) ([]Row, error) {
	row := Row{Key: "cron", State: OK, Fact: locale.Tr("admin.health.cron.ok"), Link: adminLink("/monitor/cron")}
	var failed []string
	for _, task := range cron.ListTasks() {
		if task.Status == "error" {
			failed = append(failed, locale.TrString("admin.dashboard."+task.Name)+": "+util.EllipsisDisplayString(task.LastMessage, 200))
		}
	}
	if len(failed) > 0 {
		row.State, row.Fact, row.Next = Warn, locale.Tr("admin.health.cron.failed", someNames(failed)), locale.Tr("admin.health.cron.failed.next")
	}
	return []Row{row}, nil
}

func activeRepos(ctx context.Context, ids []int64) (map[int64]*repo_model.Repository, error) {
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(repos, func(_ int64, repo *repo_model.Repository) bool { return repo.IsArchived })
	return repos, nil
}

func checkGitHubSync(ctx context.Context, locale translation.Locale) ([]Row, error) {
	var syncs []*repo_model.GitHubSync
	if err := db.GetEngine(ctx).Where(builder.Neq{"mode": repo_model.GitHubSyncOff}).OrderBy("id").
		Cols("id", "repo_id", "last_sync_unix", "last_error", "last_error_unix", "paused_until", "created_unix").Find(&syncs); err != nil {
		return nil, err
	}
	if len(syncs) == 0 {
		return nil, nil
	}
	ids := make([]int64, len(syncs))
	for i, s := range syncs {
		ids[i] = s.RepoID
	}
	repos, err := activeRepos(ctx, ids)
	if err != nil {
		return nil, err
	}
	row := Row{Key: "github_sync", State: OK, Fact: locale.TrN(len(repos), "admin.health.github_sync.ok_1", "admin.health.github_sync.ok_n", len(repos))}
	if !setting.Mirror.Enabled {
		row.State, row.Fact, row.Next = Broken, locale.TrN(len(repos), "admin.health.github_sync.disabled_1", "admin.health.github_sync.disabled_n", len(repos)), locale.Tr("admin.health.github_sync.disabled.next")
		return []Row{row}, nil
	}
	var failed []string
	var firstError string
	for _, s := range syncs {
		repo := repos[s.RepoID]
		reason := githubSyncProblem(locale, s, time.Now())
		if repo == nil || reason == "" {
			continue
		}
		if len(failed) == 0 {
			firstError, row.Link = reason, repo.Link()+"/settings/github_sync"
		}
		failed = append(failed, repo.FullName())
	}
	if len(failed) > 0 {
		row.State, row.Fact, row.Next = Broken, locale.Tr("admin.health.github_sync.failed", someNames(failed), firstError), locale.Tr("admin.health.github_sync.failed.next")
	}
	return []Row{row}, nil
}

func githubSyncProblem(locale translation.Locale, s *repo_model.GitHubSync, now time.Time) string {
	switch lastRun := max(s.LastSyncUnix, s.LastErrorUnix, s.PausedUntil, s.CreatedUnix); {
	case s.LastError != "":
		return util.EllipsisDisplayString(s.LastError, 200)
	case now.Sub(lastRun.AsTime()) > githubSyncLimit:
		return locale.TrString("admin.health.github_sync.silent")
	}
	return ""
}

func checkMirrors(ctx context.Context, locale translation.Locale) ([]Row, error) {
	if !setting.Mirror.Enabled {
		return nil, nil
	}
	var pulls []*repo_model.Mirror
	// a failed pull moves updated_unix but not last_sync_unix, and leaves the next update due
	if err := db.GetEngine(ctx).Where("updated_unix > last_sync_unix AND next_update_unix > 0 AND next_update_unix <= ?", timeutil.TimeStampNow()).OrderBy("id").Limit(50).Find(&pulls); err != nil {
		return nil, err
	}
	var pushes []*repo_model.PushMirror
	if err := db.GetEngine(ctx).Where("last_error <> ''").OrderBy("id").Limit(50).Find(&pushes); err != nil {
		return nil, err
	}
	var ids []int64
	for _, m := range pulls {
		ids = append(ids, m.RepoID)
	}
	for _, m := range pushes {
		ids = append(ids, m.RepoID)
	}
	if len(ids) == 0 {
		return []Row{{Key: "mirrors", State: OK, Fact: locale.Tr("admin.health.mirrors.ok")}}, nil
	}
	repos, err := activeRepos(ctx, ids)
	if err != nil {
		return nil, err
	}
	failing := slices.SortedFunc(maps.Values(repos), func(a, b *repo_model.Repository) int { return cmp.Compare(a.ID, b.ID) })
	if len(failing) == 0 {
		return []Row{{Key: "mirrors", State: OK, Fact: locale.Tr("admin.health.mirrors.ok")}}, nil
	}
	var names []string
	for _, repo := range failing {
		names = append(names, repo.FullName())
	}
	return []Row{{
		Key: "mirrors", State: Warn, Fact: locale.Tr("admin.health.mirrors.failed", someNames(names)),
		Next: locale.Tr("admin.health.mirrors.failed.next"), Link: failing[0].Link() + "/settings",
	}}, nil
}

// checkSignIn finds company accounts whose removal at the provider would go unnoticed here
func checkSignIn(ctx context.Context, locale translation.Locale) ([]Row, error) {
	sources, err := db.Find[auth_model.Source](ctx, auth_model.FindSourcesOptions{IsActive: optional.Some(true)})
	if err != nil {
		return nil, err
	}
	taskOff := slices.ContainsFunc(cron.ListTasks(), func(task *cron.TaskTableRow) bool {
		return task.Name == "sync_external_users" && task.Spec == "-" // a disabled task has no schedule
	})
	var rows []Row
	for _, source := range sources {
		cfg, isOAuth2 := source.Cfg.(*oauth2.Source)
		isOIDC := isOAuth2 && cfg.Provider == "openidConnect"
		if !isOIDC && !source.IsLDAP() {
			continue
		}
		row := Row{Key: "sign_in", State: OK, Fact: locale.Tr("admin.health.sign_in.ok", source.Name), Link: adminLink("/auths/" + strconv.FormatInt(source.ID, 10))}
		switch {
		case !source.IsSyncEnabled:
			row.State, row.Fact, row.Next = Warn, locale.Tr("admin.health.sign_in.sync_off", source.Name), locale.Tr("admin.health.sign_in.sync_off.next")
		case taskOff:
			row.State, row.Fact, row.Next = Warn, locale.Tr("admin.health.sign_in.task_off", source.Name), locale.Tr("admin.health.sign_in.task_off.next")
		case isOIDC:
			count, err := db.GetEngine(ctx).Where("login_source_id = ? AND refresh_token = ''", source.ID).
				In("user_id", builder.Select("id").From("`user`").Where(builder.Eq{"is_active": true, "prohibit_login": false})).
				Count(new(user_model.ExternalLoginUser))
			if err != nil {
				return nil, err
			}
			if count > 0 {
				row.State, row.Fact, row.Next = Warn, locale.TrN(count, "admin.health.sign_in.no_refresh_1", "admin.health.sign_in.no_refresh_n", count, source.Name), locale.Tr("admin.health.sign_in.no_refresh.next")
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// checkUpgrade stays silent on sites that never ran the trial merge, most sites install releases
func checkUpgrade(_ context.Context, locale translation.Locale) ([]Row, error) {
	if _, err := os.Stat(filepath.Join(StatusDir(), "upgrade.json")); err != nil {
		return nil, nil //nolint:nilerr // not in use
	}
	row := resultRow(locale, "upgrade", upgradeMaxAge)
	if row.State == Broken {
		row.State = Warn // the site itself is fine, the next update needs work
	}
	return []Row{row}, nil
}
