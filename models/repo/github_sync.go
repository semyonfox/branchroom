// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// GitHubSyncMode says which side is in charge of what. Empty means disconnected.
type GitHubSyncMode string

const (
	GitHubSyncOff    GitHubSyncMode = ""
	GitHubSyncFollow GitHubSyncMode = "follow" // everything comes from GitHub, nothing is written there
	GitHubSyncWork   GitHubSyncMode = "work"   // like follow, and people act on GitHub from here as themselves
	GitHubSyncCode   GitHubSyncMode = "code"   // branches and tags both ways, discussions from GitHub
	GitHubSyncAll    GitHubSyncMode = "all"    // branches, tags and discussions both ways
)

func (m GitHubSyncMode) WritesCode() bool { return m == GitHubSyncCode || m == GitHubSyncAll }

func (m GitHubSyncMode) WritesDiscussions() bool { return m == GitHubSyncWork || m == GitHubSyncAll }

// OwnsMerges says whether pull requests are only ever merged on GitHub
func (m GitHubSyncMode) OwnsMerges() bool { return m != GitHubSyncOff && m != GitHubSyncAll }

// GitHubSync links a repository to one GitHub repository. The row outlives a disconnect so a reconnect
// to the same GitHub repository keeps its item map and does not import everything again.
type GitHubSync struct {
	ID            int64              `xorm:"pk autoincr"`
	RepoID        int64              `xorm:"UNIQUE NOT NULL"`
	Owner         string             `xorm:"VARCHAR(100) NOT NULL"`
	Name          string             `xorm:"VARCHAR(100) NOT NULL"`
	RemoteID      int64              `xorm:"NOT NULL DEFAULT 0"` // GitHub's id of the repository, it survives a rename but not a repository made again under the same name
	Mode          GitHubSyncMode     `xorm:"VARCHAR(8) INDEX NOT NULL DEFAULT ''"`
	Token         string             `xorm:"TEXT"` // encrypted with the secret key, like Actions secrets
	WebhookSecret string             `xorm:"TEXT"` // encrypted
	Marker        string             `xorm:"VARCHAR(16) NOT NULL"`
	ConnectedByID int64              `xorm:"NOT NULL DEFAULT 0"`
	Cursor        timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // GitHub updated_at of the last imported issue or pull request
	LocalCursor   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // updated_unix of the last local change written to GitHub
	LastCommit    string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	LastSyncUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	LastError     string             `xorm:"TEXT"`
	LastErrorUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	PausedUntil   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`     // GitHub's rate limit reset
	ExportAfter   int64              `xorm:"NOT NULL DEFAULT 0"`     // the newest comment here when writing discussions to GitHub began, older ones stay here
	Imported      bool               `xorm:"NOT NULL DEFAULT false"` // the whole history was read once, so what arrives now is news
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

func (GitHubSync) TableName() string { return "branchroom_github_sync" }

func (s *GitHubSync) FullName() string { return s.Owner + "/" + s.Name }

func (s *GitHubSync) Connected() bool { return s != nil && s.Mode != GitHubSyncOff }

// GitHubSyncItem maps an issue, pull request, comment or review here to the same item on GitHub.
// RemoteID is zero while a write to GitHub is in flight, Hash is the content both sides last agreed on.
// FromGitHub stays true for items that started there, also after their author links an account here.
type GitHubSyncItem struct {
	ID            int64              `xorm:"pk autoincr"`
	RepoID        int64              `xorm:"UNIQUE(local) INDEX(remote) NOT NULL"`
	Kind          string             `xorm:"VARCHAR(16) UNIQUE(local) INDEX(remote) NOT NULL"`
	LocalID       int64              `xorm:"UNIQUE(local) NOT NULL"`
	RemoteID      int64              `xorm:"INDEX(remote) NOT NULL"`
	Hash          string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	RemoteUpdated timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	FromGitHub    bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
}

func (GitHubSyncItem) TableName() string { return "branchroom_github_sync_item" }

const (
	GitHubItemIssue   = "issue" // issues and pull requests share GitHub's numbering, RemoteID is the number
	GitHubItemComment = "comment"
	GitHubItemReview  = "review"
	GitHubItemCode    = "codecomment" // a review comment on a line, imported as a plain comment
	GitHubItemRequest = "request"     // a review request made on GitHub, RemoteID is the reviewer's GitHub account
)

// GitHubSyncRef is the commit a branch or tag last had on both sides, and why it stopped if it did
type GitHubSyncRef struct {
	ID        int64  `xorm:"pk autoincr"`
	RepoID    int64  `xorm:"UNIQUE(ref) NOT NULL"`
	RefName   string `xorm:"VARCHAR(255) UNIQUE(ref) NOT NULL"`
	Base      string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	LocalSHA  string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	RemoteSHA string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Problem   string `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
}

func (GitHubSyncRef) TableName() string { return "branchroom_github_sync_ref" }

const (
	GitHubRefDiverged       = "diverged"
	GitHubRefSecret         = "secret"
	GitHubRefRefused        = "refused"
	GitHubRefDeletedRemote  = "deleted_on_github"
	GitHubRefChangedAndGone = "changed_here_deleted_there"
)

func (r *GitHubSyncRef) ShortName() string {
	return strings.TrimPrefix(strings.TrimPrefix(r.RefName, "refs/heads/"), "refs/tags/")
}

// CanDropLocal is for a branch with commits only here. A tag never moves, and the other problems are solved elsewhere.
func (r *GitHubSyncRef) CanDropLocal() bool {
	return strings.HasPrefix(r.RefName, "refs/heads/") && (r.Problem == GitHubRefDiverged || r.Problem == GitHubRefChangedAndGone)
}

// DroppingLocal is between giving the commits here up and the sync that replaces them
func (r *GitHubSyncRef) DroppingLocal() bool {
	return r.CanDropLocal() && r.Base == r.LocalSHA
}

func init() {
	db.RegisterModel(new(GitHubSync))
	db.RegisterModel(new(GitHubSyncItem))
	db.RegisterModel(new(GitHubSyncRef))
}

// GetGitHubSync returns nil when the repository was never connected
func GetGitHubSync(ctx context.Context, repoID int64) (*GitHubSync, error) {
	s := new(GitHubSync)
	has, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Get(s)
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}

func FindGitHubSyncsDue(ctx context.Context, now timeutil.TimeStamp) ([]*GitHubSync, error) {
	syncs := make([]*GitHubSync, 0, 10)
	return syncs, db.GetEngine(ctx).Where(builder.Neq{"mode": GitHubSyncOff}.And(builder.Lte{"paused_until": now})).OrderBy("id").Find(&syncs)
}

func InsertGitHubSync(ctx context.Context, s *GitHubSync) error {
	return db.Insert(ctx, s)
}

func UpdateGitHubSyncCols(ctx context.Context, s *GitHubSync, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(s.ID).Cols(cols...).Update(s)
	return err
}

// ForgetGitHubTokensOf drops the tokens a person connected repositories with. Their sync stops until somebody connects them again.
func ForgetGitHubTokensOf(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Where("connected_by_id = ?", userID).Cols("token").Update(new(GitHubSync))
	return err
}

// keep the sync position and pending merges for the new owner to reconnect
func ForgetGitHubCredentialsForTransfer(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Cols("token", "webhook_secret").Update(new(GitHubSync))
	return err
}

func GetGitHubSyncItemByRemote(ctx context.Context, repoID int64, kind string, remoteID int64) (*GitHubSyncItem, error) {
	item := new(GitHubSyncItem)
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND kind = ? AND remote_id = ?", repoID, kind, remoteID).Get(item)
	if err != nil || !has {
		return nil, err
	}
	return item, nil
}

func GetGitHubSyncItemByLocal(ctx context.Context, repoID int64, kind string, localID int64) (*GitHubSyncItem, error) {
	item := new(GitHubSyncItem)
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND kind = ? AND local_id = ?", repoID, kind, localID).Get(item)
	if err != nil || !has {
		return nil, err
	}
	return item, nil
}

func InsertGitHubSyncItem(ctx context.Context, item *GitHubSyncItem) error {
	return db.Insert(ctx, item)
}

func CountGitHubSyncItems(ctx context.Context, repoID int64, kind string) (int64, error) {
	return db.GetEngine(ctx).Where("repo_id = ? AND kind = ?", repoID, kind).Count(new(GitHubSyncItem))
}

func UpdateGitHubSyncItem(ctx context.Context, item *GitHubSyncItem) error {
	_, err := db.GetEngine(ctx).ID(item.ID).Cols("remote_id", "hash", "remote_updated").Update(item)
	return err
}

func DeleteGitHubSyncItem(ctx context.Context, item *GitHubSyncItem) error {
	_, err := db.GetEngine(ctx).ID(item.ID).Delete(new(GitHubSyncItem))
	return err
}

// FindPendingGitHubSyncItems lists writes to GitHub that may or may not have happened
func FindPendingGitHubSyncItems(ctx context.Context, repoID int64) ([]*GitHubSyncItem, error) {
	items := make([]*GitHubSyncItem, 0, 4)
	return items, db.GetEngine(ctx).Where("repo_id = ? AND remote_id = 0", repoID).OrderBy("id").Find(&items)
}

func ResetGitHubSyncState(ctx context.Context, repoID int64) error {
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(GitHubSyncItem)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(GitHubSyncRef))
	return err
}

func FindGitHubSyncRefs(ctx context.Context, repoID int64) ([]*GitHubSyncRef, error) {
	refs := make([]*GitHubSyncRef, 0, 8)
	return refs, db.GetEngine(ctx).Where("repo_id = ?", repoID).OrderBy("ref_name").Find(&refs)
}

func SaveGitHubSyncRef(ctx context.Context, ref *GitHubSyncRef) error {
	if ref.ID == 0 {
		return db.Insert(ctx, ref)
	}
	_, err := db.GetEngine(ctx).ID(ref.ID).AllCols().Update(ref)
	return err
}

// AgreeGitHubSyncRef lets the next sync treat a stopped branch as unchanged here. It only does so for the commit the
// person saw, so anything that arrives meanwhile stays.
func AgreeGitHubSyncRef(ctx context.Context, repoID int64, refName, localSHA string) (bool, error) {
	n, err := db.GetEngine(ctx).Where("repo_id = ? AND ref_name = ? AND local_sha = ?", repoID, refName, localSHA).
		In("problem", GitHubRefDiverged, GitHubRefChangedAndGone).Cols("base").Update(&GitHubSyncRef{Base: localSHA})
	return n > 0, err
}

func DeleteGitHubSyncRef(ctx context.Context, ref *GitHubSyncRef) error {
	_, err := db.GetEngine(ctx).ID(ref.ID).Delete(new(GitHubSyncRef))
	return err
}
