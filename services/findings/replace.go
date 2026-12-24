// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package findings keeps what bots and scanners report about a ref. A report replaces the previous one,
// so a finding that is still there stays one row and one that is gone counts as fixed.
package findings

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	audit_model "gitea.dev/models/audit"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	commitstatus_service "gitea.dev/services/repository/commitstatus"
)

const (
	MaxFindings   = 5000
	maxMessage    = 4000
	maxSourceName = 100
	maxLineSource = 1024 * 1024 // lines of larger files are told apart by their order only
)

// ErrOutdated means a report for a newer commit of the ref is already here
var ErrOutdated = util.ErrorWrap(util.ErrConflict, "a report for a newer commit is already here")

func refuse(message string, args ...any) error {
	return util.ErrorWrap(util.ErrUnprocessableContent, message, args...)
}

type Report struct {
	Ref       string // refs/heads/... or refs/pull/N/head
	HeadSHA   string
	Source    string
	Category  string // tells apart reports of one source on the same ref, like one per language
	Findings  []*Reported
	Truncated bool
}

type Reported struct {
	Path        string
	Line        int
	EndLine     int
	Severity    branchroom_model.FindingSeverity
	Rule        string
	Message     string
	Fingerprint string // the reporter's own ID for the finding, optional
}

func (r *Report) normalize() error {
	r.Source = strings.Join(strings.Fields(cleanText(r.Source)), " ")
	r.Category = cleanText(r.Category)
	if r.Source == "" || len(r.Source) > maxSourceName {
		return refuse("source must be 1 to %d characters", maxSourceName)
	}
	if len(r.Category) > 255 {
		return refuse("category must be at most 255 characters")
	}
	if len(r.Findings) > MaxFindings {
		return refuse("a report can hold at most %d findings", MaxFindings)
	}
	for _, f := range r.Findings {
		f.Message = strings.TrimSpace(cleanText(f.Message))
		rule := strings.TrimSpace(cleanText(f.Rule))
		f.Rule = util.TruncateRunes(rule, 255)
		if f.Message == "" {
			f.Message = f.Rule
		}
		if f.Message == "" {
			return refuse("every finding needs a message or a rule")
		}
		message := util.TruncateRunes(f.Message, maxMessage)
		if f.Rule != rule || message != f.Message {
			r.Truncated = true
		}
		f.Message = message
		f.Path = cleanPath(f.Path)
		f.Line, f.EndLine = max(f.Line, 0), max(f.EndLine, 0)
		if f.Path == "" {
			f.Line, f.EndLine = 0, 0
		}
		switch f.Severity {
		case "":
			f.Severity = branchroom_model.FindingWarning
		case branchroom_model.FindingError, branchroom_model.FindingWarning, branchroom_model.FindingNote:
		default:
			return refuse("severity must be error, warning or note")
		}
	}
	return nil
}

// cleanText leaves out what PostgreSQL and MySQL refuse to store
func cleanText(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
}

// cleanPath returns "" for a path outside the repository or one the database can't store, the finding then belongs to no file
func cleanPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	if p == "" || strings.HasPrefix(p, "/") || len(p) > 4096 || !utf8.ValidString(p) || strings.ContainsAny(p, "\x00\r\n") || slices.Contains(strings.Split(p, "/"), "..") {
		return ""
	}
	return p
}

// NormalizeRef maps GitHub's merge ref to the pull request, which is what gets the findings
func NormalizeRef(ref string) (string, error) {
	name := git.RefName(ref)
	if index := pullIndex(ref); index > 0 {
		return fmt.Sprintf("%s%d/head", git.PullPrefix, index), nil
	}
	if (name.IsBranch() || name.IsTag()) && len(ref) <= 255 {
		return ref, nil
	}
	return "", refuse("ref must be a full branch, tag or pull request ref, like refs/heads/main")
}

func pullIndex(ref string) int64 {
	rest, ok := strings.CutPrefix(ref, git.PullPrefix)
	if !ok {
		return 0
	}
	number, kind, _ := strings.Cut(rest, "/")
	if kind != "head" && kind != "merge" {
		return 0
	}
	index, _ := strconv.ParseInt(number, 10, 64)
	return index
}

// Replace stores a report and sets the check on its commit. It returns the scan's ID, also with ErrOutdated.
func Replace(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, doer *user_model.User, r *Report) (scanID int64, err error) {
	if err := r.normalize(); err != nil {
		return 0, err
	}
	commit, err := gitRepo.GetCommit(ctx, r.HeadSHA)
	if git.IsErrNotExist(err) || err == nil && commit.ID.String() != r.HeadSHA {
		return 0, refuse("commit %s does not exist in this repository", r.HeadSHA)
	} else if err != nil {
		return 0, err
	}
	tipID, err := gitRepo.GetRefCommitID(ctx, r.Ref)
	if err != nil {
		return 0, refuse("%s does not exist in this repository", r.Ref)
	}
	tip, err := gitRepo.GetCommit(ctx, tipID)
	if err != nil {
		return 0, err
	}
	if tip.ID.String() != r.HeadSHA {
		if on, err := tip.HasPreviousCommit(ctx, gitRepo, commit.ID); err != nil {
			return 0, err
		} else if !on {
			return 0, refuse("commit %s is not on %s", r.HeadSHA, r.Ref)
		}
	}
	prints, err := fingerprints(ctx, gitRepo, commit, r.Findings)
	if err != nil {
		return 0, err
	}

	err = withLock(ctx, repo.ID, func(ctx context.Context) error {
		scan, err := branchroom_model.FindScan(ctx, &branchroom_model.Scan{RepoID: repo.ID, ReporterID: doer.ID, Ref: r.Ref, Source: r.Source, Category: r.Category})
		if err != nil {
			return err
		}
		if scan != nil && scan.HeadSHA != r.HeadSHA {
			if before, err := gitRepo.GetCommit(ctx, scan.HeadSHA); err == nil {
				if newer, err := before.HasPreviousCommit(ctx, gitRepo, commit.ID); err != nil {
					return err
				} else if newer {
					scanID = scan.ID
					return ErrOutdated
				}
			}
		}
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			if scan == nil {
				scan = &branchroom_model.Scan{RepoID: repo.ID, ReporterID: doer.ID, Ref: r.Ref, Source: r.Source, Category: r.Category, HeadSHA: r.HeadSHA}
				if err := db.Insert(ctx, scan); err != nil {
					return err
				}
			} else {
				scan.HeadSHA = r.HeadSHA
				if _, err := db.GetEngine(ctx).ID(scan.ID).Cols("head_sha").Update(scan); err != nil {
					return err
				}
			}
			scanID = scan.ID
			return replaceFindings(ctx, scan, r.Findings, prints)
		}); err != nil {
			return err
		}
		return setCheck(ctx, repo, doer, scan)
	})
	return scanID, err
}

func withLock(ctx context.Context, repoID int64, f func(context.Context) error) error {
	return globallock.LockAndDo(ctx, fmt.Sprintf("findings_%d", repoID), f)
}

func replaceFindings(ctx context.Context, scan *branchroom_model.Scan, reported []*Reported, prints []string) error {
	old, err := branchroom_model.FindFindingsOfScan(ctx, scan.ID)
	if err != nil {
		return err
	}
	known := make(map[string]*branchroom_model.Finding, len(old))
	for _, f := range old {
		known[f.Fingerprint] = f
	}
	dismissed, err := dismissedElsewhere(ctx, scan)
	if err != nil {
		return err
	}

	var added []*branchroom_model.Finding
	seen := make(map[string]bool, len(reported))
	for i, r := range reported {
		if seen[prints[i]] {
			continue // the reporter gave two findings the same ID
		}
		seen[prints[i]] = true
		next := branchroom_model.Finding{
			ScanID: scan.ID, Fingerprint: prints[i], State: branchroom_model.FindingOpen, Severity: r.Severity,
			Rule: r.Rule, Message: r.Message, Path: r.Path, Line: r.Line, EndLine: r.EndLine,
		}
		f := known[prints[i]]
		if f == nil {
			if by := dismissed[prints[i]]; by != 0 {
				next.State, next.DismissedBy = branchroom_model.FindingDismissed, by
			}
			added = append(added, &next)
			continue
		}
		if f.DismissedBy != 0 {
			next.State, next.DismissedBy = branchroom_model.FindingDismissed, f.DismissedBy
		}
		next.ID, next.CreatedUnix, next.UpdatedUnix = f.ID, f.CreatedUnix, f.UpdatedUnix
		if next == *f {
			continue
		}
		if _, err := db.GetEngine(ctx).ID(f.ID).Cols("state", "severity", "rule", "message", "path", "line", "end_line").Update(&next); err != nil {
			return err
		}
	}
	for _, f := range old {
		if !seen[f.Fingerprint] && f.State != branchroom_model.FindingFixed {
			if _, err := db.GetEngine(ctx).ID(f.ID).Cols("state").Update(&branchroom_model.Finding{State: branchroom_model.FindingFixed}); err != nil {
				return err
			}
		}
	}
	for chunk := range slices.Chunk(added, 50) {
		if err := db.Insert(ctx, chunk); err != nil {
			return err
		}
	}
	return nil
}

// dismissedElsewhere keeps a false alarm dismissed on a pull request from coming back once it is merged
func dismissedElsewhere(ctx context.Context, scan *branchroom_model.Scan) (map[string]int64, error) {
	var rows []struct {
		Fingerprint string
		DismissedBy int64
	}
	err := db.GetEngine(ctx).Table("branchroom_finding").Select("branchroom_finding.fingerprint, branchroom_finding.dismissed_by").
		Join("INNER", "branchroom_scan", "branchroom_scan.id = branchroom_finding.scan_id").
		Where("branchroom_scan.repo_id = ? AND branchroom_scan.source = ? AND branchroom_finding.dismissed_by <> 0", scan.RepoID, scan.Source).
		Find(&rows)
	if err != nil {
		return nil, err
	}
	by := make(map[string]int64, len(rows))
	for _, row := range rows {
		by[row.Fingerprint] = row.DismissedBy
	}
	return by, nil
}

// fingerprints identifies a finding by its rule, file and line text, never by its line number, so it survives edits above it
func fingerprints(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, reported []*Reported) ([]string, error) {
	files := make(map[string][]string)
	count := make(map[string]int)
	prints := make([]string, len(reported))
	for i, r := range reported {
		if r.Fingerprint != "" {
			prints[i] = hash("id", r.Fingerprint)
			continue
		}
		lines, ok := files[r.Path]
		if !ok && r.Path != "" {
			if blob, err := commit.GetBlobByPath(ctx, gitRepo, r.Path); err == nil {
				text, err := blob.GetBlobContent(ctx, maxLineSource)
				if err != nil {
					return nil, err
				}
				lines = strings.Split(text, "\n")
			} else if !git.IsErrNotExist(err) {
				return nil, err
			}
			files[r.Path] = lines
		}
		text := ""
		if r.Line > 0 && r.Line <= len(lines) {
			text = strings.Join(strings.Fields(lines[r.Line-1]), " ")
		}
		key := hash("line", r.Rule, r.Path, text)
		prints[i] = hash(key, strconv.Itoa(count[key]))
		count[key]++
	}
	return prints, nil
}

func hash(parts ...string) string {
	sum := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(sum, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// ForRef returns the scans of a ref with their open and dismissed findings, the most severe first.
// For a pull request it marks those that its target branch has as well.
func ForRef(ctx context.Context, repoID int64, ref string) ([]*branchroom_model.Scan, []*branchroom_model.Finding, error) {
	scans, found, err := branchroom_model.FindFindingsOfRef(ctx, repoID, ref)
	if err != nil {
		return nil, nil, err
	}
	if index := pullIndex(ref); index > 0 && len(found) > 0 {
		pr, err := issues_model.GetPullRequestByIndex(ctx, repoID, index)
		if err != nil {
			return nil, nil, err
		}
		_, base, err := branchroom_model.FindFindingsOfRef(ctx, repoID, git.BranchPrefix+pr.BaseBranch)
		if err != nil {
			return nil, nil, err
		}
		onBase := make(map[string]bool, len(base))
		for _, f := range base {
			onBase[f.Scan.Source+"\x00"+f.Fingerprint] = true
		}
		for _, f := range found {
			f.OnBase = !pr.HasMerged && onBase[f.Scan.Source+"\x00"+f.Fingerprint]
		}
	}
	rank := map[branchroom_model.FindingSeverity]int{branchroom_model.FindingError: 0, branchroom_model.FindingWarning: 1, branchroom_model.FindingNote: 2}
	slices.SortStableFunc(found, func(a, b *branchroom_model.Finding) int {
		return cmp.Or(cmp.Compare(rank[a.Severity], rank[b.Severity]), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
	})
	return scans, found, nil
}

// SetDismissed dismisses a finding as a false alarm or opens it again, and updates its check
func SetDismissed(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, id int64, dismiss bool) (*branchroom_model.Finding, error) {
	var f *branchroom_model.Finding
	changed := false
	err := withLock(ctx, repo.ID, func(ctx context.Context) (err error) {
		if f, err = branchroom_model.GetFinding(ctx, repo.ID, id); err != nil {
			return err
		}
		if f == nil {
			return util.NewNotExistErrorf("finding %d does not exist", id)
		}
		if f.State == branchroom_model.FindingFixed {
			return refuse("finding %d is already fixed", id)
		}
		changed = dismiss != (f.State == branchroom_model.FindingDismissed)
		f.State, f.DismissedBy = branchroom_model.FindingOpen, 0
		if dismiss {
			f.State, f.DismissedBy = branchroom_model.FindingDismissed, doer.ID
		}
		if _, err := db.GetEngine(ctx).ID(f.ID).Cols("state", "dismissed_by").Update(f); err != nil {
			return err
		}
		return setCheck(ctx, repo, doer, f.Scan)
	})
	if err == nil && changed {
		action := util.Iif(dismiss, audit_model.RepositoryFindingDismiss, audit_model.RepositoryFindingReopen)
		audit.RecordAs(ctx, doer, action, repo, "finding", f.ID, "source", f.Scan.Source, "rule", f.Rule, "path", f.Path)
	}
	return f, err
}

// setCheck reports on everything the source found at the scan's commit, so several categories share one check
func setCheck(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, scan *branchroom_model.Scan) error {
	_, found, err := ForRef(ctx, repo.ID, scan.Ref)
	if err != nil {
		return err
	}
	count := make(map[branchroom_model.FindingSeverity]int)
	onBase := 0
	for _, f := range found {
		if f.Scan.Source != scan.Source || f.Scan.HeadSHA != scan.HeadSHA || f.State != branchroom_model.FindingOpen {
			continue
		}
		if f.OnBase {
			onBase++
			continue
		}
		count[f.Severity]++
	}
	var parts []string
	for _, severity := range []branchroom_model.FindingSeverity{branchroom_model.FindingError, branchroom_model.FindingWarning, branchroom_model.FindingNote} {
		if n := count[severity]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s%s", n, severity, util.Iif(n == 1, "", "s")))
		}
	}
	description := "No findings"
	index := pullIndex(scan.Ref)
	if index > 0 {
		description = "No new findings"
	}
	if len(parts) > 0 {
		description = strings.Join(parts, ", ")
	}
	if onBase > 0 {
		description += fmt.Sprintf(", %d already on the target branch", onBase)
	}
	target := ""
	if index > 0 {
		target = fmt.Sprintf("%s/pulls/%d/files#findings", repo.HTMLURL(ctx), index)
	}
	return commitstatus_service.CreateCommitStatus(ctx, repo, doer, scan.HeadSHA, &git_model.CommitStatus{
		State:       util.Iif(count[branchroom_model.FindingError] > 0, commitstatus.CommitStatusFailure, commitstatus.CommitStatusSuccess),
		Context:     "scan/" + scan.Source,
		Description: description,
		TargetURL:   target,
	})
}
