// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"fmt"
	"slices"
	"strings"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/migration"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	issue_service "gitea.dev/services/issue"
	"gitea.dev/services/migrations"
	mirror_service "gitea.dev/services/mirror"
)

var (
	ErrSwitchBlocked = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.settings.github_sync.switch.blocked")
	errNotFollowing  = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.settings.github_sync.switch.not_following")
	errNotSwitched   = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.settings.github_sync.back.not_switched")
)

// SwitchCheck is one line of the checklist before this side takes over from GitHub
type SwitchCheck struct {
	Key    string // completes the locale key
	OK     bool
	Blocks bool
	Detail string
	Counts bool // GitHub and Here hold totals
	GitHub int64
	Here   int64
}

// Preflight lists what stands in the way of taking over from GitHub, and what will be different afterwards
func Preflight(ctx context.Context, repo *repo_model.Repository) ([]SwitchCheck, error) {
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	if !s.Connected() || !s.Mode.OwnsMerges() {
		return nil, errNotFollowing
	}
	checks, err := localChecks(ctx, s, repo)
	if err != nil {
		return nil, err
	}
	counts, err := countChecks(ctx, s, repo)
	return append(checks, counts...), err
}

func localChecks(ctx context.Context, s *repo_model.GitHubSync, repo *repo_model.Repository) ([]SwitchCheck, error) {
	refs, err := repo_model.FindGitHubSyncRefs(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	var stopped []string
	for _, ref := range refs {
		if ref.Problem != "" {
			stopped = append(stopped, git.RefName(ref.RefName).ShortName())
		}
	}
	pendingItems, err := repo_model.FindPendingGitHubSyncItems(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	merges, err := repo_model.FindWaitingGitHubMerges(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	var forks []*issues_model.PullRequest
	if err := db.GetEngine(ctx).Table("pull_request").Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Where("issue.repo_id = ? AND issue.is_closed = ? AND pull_request.has_merged = ? AND pull_request.flow = ?", repo.ID, false, false, issues_model.PullRequestFlowAGit).
		Select("pull_request.*").OrderBy("pull_request.`index`").Find(&forks); err != nil {
		return nil, err
	}
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, repo.ID, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	// a check that GitHub reported never comes again afterwards
	required := rule != nil && rule.EnableStatusCheck && len(rule.StatusCheckContexts) > 0 &&
		!slices.ContainsFunc(rule.StatusCheckContexts, func(name string) bool { return strings.HasPrefix(name, checkPrefix) })
	return []SwitchCheck{
		{Key: "synced", OK: s.LastSyncUnix > 0 && s.LastError == "", Blocks: true, Detail: s.LastError},
		{Key: "refs", OK: len(stopped) == 0, Blocks: true, Detail: strings.Join(stopped, ", ")},
		{Key: "pending", OK: len(pendingItems) == 0, Blocks: true},
		{Key: "merges", OK: len(merges) == 0, Blocks: true},
		{Key: "actions", OK: setting.Actions.Enabled && repo.UnitEnabled(ctx, unit.TypeActions)},
		{Key: "required_checks", OK: required, Detail: repo.DefaultBranch},
		{Key: "forks", OK: len(forks) == 0, Detail: PullNumbers(forks)},
	}, nil
}

// countChecks compares how much there is on GitHub with what was copied
func countChecks(ctx context.Context, s *repo_model.GitHubSync, repo *repo_model.Repository) ([]SwitchCheck, error) {
	client, err := clientFor(s)
	if err != nil {
		return nil, err
	}
	totals, err := migrations.GitHubTotals(ctx, client, s.Owner, s.Name)
	if err != nil {
		return nil, classify(err)
	}

	mapped := func(isPull bool) (int64, error) {
		return db.GetEngine(ctx).Table("issue").
			Join("INNER", []string{"branchroom_github_sync_item", "item"}, "item.local_id = issue.id AND item.repo_id = issue.repo_id AND item.kind = ? AND item.remote_id <> 0", repo_model.GitHubItemIssue).
			Where("issue.repo_id = ? AND issue.is_pull = ?", repo.ID, isPull).Count()
	}
	issuesHere, err := mapped(false)
	if err != nil {
		return nil, err
	}
	pullsHere, err := mapped(true)
	if err != nil {
		return nil, err
	}
	releasesHere, err := db.Count[repo_model.Release](ctx, repo_model.FindReleasesOptions{RepoID: repo.ID, IncludeDrafts: true})
	if err != nil {
		return nil, err
	}
	var checks []SwitchCheck
	for _, line := range []struct {
		kind migration.CountKind
		here int64
	}{{migration.CountIssues, issuesHere}, {migration.CountPulls, pullsHere}, {migration.CountReleases, releasesHere}} {
		if total, known := totals[line.kind]; known {
			checks = append(checks, SwitchCheck{Key: string(line.kind), OK: total <= line.here, Counts: true, GitHub: total, Here: line.here})
		}
	}
	return checks, nil
}

// SwitchOver makes this side the only place the project is worked on. With copyTo everything is pushed there from now on, by force.
func SwitchOver(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, copyTo string) error {
	release, err := globallock.Lock(ctx, lockKey(repo.ID))
	if err != nil {
		return err
	}
	defer release()
	if copyTo != "" && setting.Mirror.DisableNewPush {
		return ErrPushDisabled
	}
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !s.Connected() || !s.Mode.OwnsMerges() {
		return errNotFollowing
	}
	if _, err := runLocked(ctx, repo.ID); err != nil {
		return err
	}
	if s, err = repo_model.GetGitHubSync(ctx, repo.ID); err != nil {
		return err
	}
	checks, err := localChecks(ctx, s, repo)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(checks, func(check SwitchCheck) bool { return check.Blocks && !check.OK }) {
		return ErrSwitchBlocked
	}
	var drafts []*issues_model.Issue
	if err := db.GetEngine(ctx).Table("issue").Join("INNER", "pull_request", "pull_request.issue_id = issue.id").
		Join("INNER", []string{"branchroom_github_pull", "known"}, "known.pull_id = pull_request.id").
		Where("issue.repo_id = ? AND issue.is_closed = ? AND known.draft = ?", repo.ID, false, true).Select("issue.*").Find(&drafts); err != nil {
		return err
	}

	var pushMirror *repo_model.PushMirror
	if copyTo != "" {
		if pushMirror, err = mirror_service.CreatePushMirror(ctx, doer, repo, copyTo, setting.Mirror.DefaultInterval, true); err != nil {
			return err
		}
	}
	if err := disconnectLocked(ctx, s, repo); err != nil {
		if pushMirror != nil {
			if removeErr := mirror_service.DeleteRepoPushMirrorByID(ctx, repo.ID, pushMirror.ID); removeErr != nil {
				return fmt.Errorf("SwitchOver: %w, and the push mirror stays: %w", err, removeErr)
			}
		}
		return err
	}
	audit.Record(ctx, audit_model.RepositoryGitHubSyncSwitch, repo, "github_repository", s.FullName())
	if pushMirror != nil {
		mirror_service.AddPushMirrorToQueue(pushMirror.ID)
	}
	for _, issue := range drafts { // only a title makes a draft here
		if !issues_model.HasWorkInProgressPrefix(issue.Title) {
			if err := issue_service.ChangeTitle(ctx, issue, doer, setting.Repository.PullRequest.WorkInProgressPrefixes[0]+" "+issue.Title); err != nil {
				return fmt.Errorf("SwitchOver: draft #%d: %w", issue.Index, err)
			}
		}
	}
	return nil
}

// LeftBehind is an issue or pull request with something on this side that GitHub does not get
type LeftBehind struct {
	*issues_model.Issue
	Reason string // completes the locale key
}

// SwitchBack puts GitHub in charge again. Commits made here are pushed there first, never by force, and everything
// else that happened here since the switch stays here and is returned for a person to look at.
func SwitchBack(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, token string) (webhookSecret string, left []LeftBehind, err error) {
	webhookSecret, left, err = switchBack(ctx, doer, repo, token)
	if err == nil {
		RequestSync(repo.ID)
	}
	return webhookSecret, left, err
}

func switchBack(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, token string) (webhookSecret string, left []LeftBehind, err error) {
	release, err := globallock.Lock(ctx, lockKey(repo.ID))
	if err != nil {
		return "", nil, err
	}
	defer release()
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return "", nil, err
	}
	if s == nil || s.Connected() || repo.IsMirror {
		return "", nil, errNotSwitched
	}
	if err := allowed(repo_model.GitHubSyncCode); err != nil {
		return "", nil, err
	}
	if !setting.HasSecretKey() {
		return "", nil, ErrNoSecretKey
	}
	client, err := newClient(token)
	if err != nil {
		return "", nil, err
	}
	gh, err := remoteRepo(ctx, client, s)
	if err != nil {
		return "", nil, err
	}
	if err := checkWritable(repo_model.GitHubSyncCode, repo, gh); err != nil {
		return "", nil, err
	}

	// a push mirror would overwrite what is made on GitHub from now on
	pushMirrors, _, err := repo_model.GetPushMirrorsByRepoID(ctx, repo.ID, db.ListOptionsAll)
	if err != nil {
		return "", nil, err
	}
	for _, pushMirror := range pushMirrors {
		address := strings.ReplaceAll(strings.ToLower(strings.TrimSuffix(pushMirror.RemoteAddress, ".git")), ":", "/")
		if strings.HasSuffix(address, "/"+strings.ToLower(s.FullName())) {
			if err := mirror_service.DeleteRepoPushMirrorByID(ctx, repo.ID, pushMirror.ID); err != nil {
				return "", nil, err
			}
		}
	}

	s.ConnectedByID = doer.ID
	if s.Token, err = encrypt(token); err != nil {
		return "", nil, err
	}
	problems, err := syncRefs(ctx, s, repo, true)
	if err != nil {
		return "", nil, err
	}
	if len(problems) > 0 {
		return "", nil, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.settings.github_sync.back.refs", strings.Join(problems, ", "))
	}

	if left, err = leftBehind(ctx, repo); err != nil {
		return "", nil, err
	}
	webhookSecret, err = connectLocked(ctx, doer, repo, ConnectOptions{Repository: s.FullName(), Token: token, Mode: repo_model.GitHubSyncWork})
	if err != nil {
		return "", nil, err
	}
	audit.Record(ctx, audit_model.RepositoryGitHubSyncSwitchBack, repo, "github_repository", s.FullName())
	return webhookSecret, left, nil
}

func leftBehind(ctx context.Context, repo *repo_model.Repository) ([]LeftBehind, error) {
	var local []*issues_model.Issue
	if err := db.GetEngine(ctx).Table("issue").
		Join("LEFT", []string{"branchroom_github_sync_item", "item"}, "item.local_id = issue.id AND item.repo_id = issue.repo_id AND item.kind = ? AND item.remote_id <> 0", repo_model.GitHubItemIssue).
		Where("issue.repo_id = ? AND item.id IS NULL", repo.ID).Select("issue.*").OrderBy("issue.`index`").Find(&local); err != nil {
		return nil, err
	}
	left := make([]LeftBehind, 0, len(local))
	for _, issue := range local {
		left = append(left, LeftBehind{Issue: issue, Reason: "opened"})
	}
	err := eachChanged(ctx, repo.ID, func(issue *issues_model.Issue, _ *repo_model.GitHubSyncItem, _ string) error {
		if issue == nil {
			return nil
		}
		reason := "changed"
		if issue.IsPull {
			if err := issue.LoadPullRequest(ctx); err != nil {
				return err
			}
			if issue.PullRequest.HasMerged {
				reason = "merged"
			}
		}
		left = append(left, LeftBehind{Issue: issue, Reason: reason})
		return nil
	})
	return left, err
}
