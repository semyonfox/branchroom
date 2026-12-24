// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package migrations

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/actions"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	base "gitea.dev/modules/migration"

	"github.com/google/go-github/v93/github"
	"xorm.io/builder"
)

// largeUpload is the biggest request that common proxies such as Cloudflare's free plan let through
const largeUpload = 100 * 1024 * 1024

// countingUploader keeps how much the source handed over, to compare with what is here afterwards
type countingUploader struct {
	base.Uploader
	source map[base.CountKind]int64
}

func (u *countingUploader) CreateIssues(ctx context.Context, issues ...*base.Issue) error {
	u.source[base.CountIssues] += int64(len(issues))
	return u.Uploader.CreateIssues(ctx, issues...)
}

func (u *countingUploader) CreatePullRequests(ctx context.Context, prs ...*base.PullRequest) error {
	u.source[base.CountPulls] += int64(len(prs))
	return u.Uploader.CreatePullRequests(ctx, prs...)
}

func (u *countingUploader) CreateReleases(ctx context.Context, releases ...*base.Release) error {
	u.source[base.CountReleases] += int64(len(releases))
	return u.Uploader.CreateReleases(ctx, releases...)
}

func (u *countingUploader) CreateComments(ctx context.Context, comments ...*base.Comment) error {
	for _, comment := range comments {
		if comment.CommentType == "" || comment.CommentType == issues_model.CommentTypeComment.String() {
			u.source[base.CountComments]++
		}
	}
	return u.Uploader.CreateComments(ctx, comments...)
}

func (u *countingUploader) CreateReviews(ctx context.Context, reviews ...*base.Review) error {
	for _, review := range reviews {
		if review.State != base.ReviewStateRequestReview && review.State != base.ReviewStatePending {
			u.source[base.CountReviews]++
		}
	}
	return u.Uploader.CreateReviews(ctx, reviews...)
}

// GitHubTotals asks GitHub how much a repository has. With one item to a page, the number of the last page is the total.
// A total GitHub does not give is left out.
func GitHubTotals(ctx context.Context, client *github.Client, owner, name string) (map[base.CountKind]int64, error) {
	totals := map[base.CountKind]int64{}
	one := github.ListOptions{PerPage: 1}
	note := func(kind base.CountKind, found int, resp *github.Response, err error) error {
		switch {
		case err != nil:
			return err
		case resp.LastPage > 0:
			totals[kind] = int64(resp.LastPage)
		case resp.NextPage == 0 && resp.After == "":
			totals[kind] = int64(found)
		}
		return nil
	}
	issues, resp, err := client.Issues.ListByRepo(ctx, owner, name, &github.IssueListByRepoOptions{State: "all", ListOptions: one})
	if err := note(base.CountIssues, len(issues), resp, err); err != nil {
		return nil, err
	}
	pulls, resp, err := client.PullRequests.List(ctx, owner, name, &github.PullRequestListOptions{State: "all", ListOptions: one})
	if err := note(base.CountPulls, len(pulls), resp, err); err != nil {
		return nil, err
	}
	comments, resp, err := client.Issues.ListComments(ctx, owner, name, 0, &github.IssueListCommentsOptions{ListOptions: one})
	if err := note(base.CountComments, len(comments), resp, err); err != nil {
		return nil, err
	}
	releases, resp, err := client.Repositories.ListReleases(ctx, owner, name, &one)
	if err := note(base.CountReleases, len(releases), resp, err); err != nil {
		return nil, err
	}
	both, okIssues := totals[base.CountIssues] // GitHub lists pull requests as issues too
	pullTotal, okPulls := totals[base.CountPulls]
	if okIssues && okPulls {
		totals[base.CountIssues] = both - pullTotal
	} else {
		delete(totals, base.CountIssues)
	}
	return totals, nil
}

func countHere(ctx context.Context, repoID int64) (map[base.CountKind]int64, error) {
	here := map[base.CountKind]int64{}
	onIssues := func(table string, types ...any) (int64, error) {
		return db.GetEngine(ctx).Table(table).Join("INNER", "issue", "issue.id = "+table+".issue_id").
			Where(builder.Eq{"issue.repo_id": repoID}.And(builder.In(table+".type", types...))).Count()
	}
	for kind, count := range map[base.CountKind]func() (int64, error){
		base.CountIssues: func() (int64, error) {
			return db.GetEngine(ctx).Where("repo_id = ? AND is_pull = ?", repoID, false).Count(new(issues_model.Issue))
		},
		base.CountPulls: func() (int64, error) {
			return db.GetEngine(ctx).Where("repo_id = ? AND is_pull = ?", repoID, true).Count(new(issues_model.Issue))
		},
		base.CountComments: func() (int64, error) {
			return onIssues("comment", issues_model.CommentTypeComment)
		},
		base.CountReviews: func() (int64, error) {
			return onIssues("review", issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment)
		},
		base.CountReleases: func() (int64, error) {
			return db.Count[repo_model.Release](ctx, repo_model.FindReleasesOptions{RepoID: repoID, IncludeDrafts: true})
		},
	} {
		n, err := count()
		if err != nil {
			return nil, err
		}
		here[kind] = n
	}
	return here, nil
}

// reportCounts adds to the migration report how much arrived and what about the workflows and files needs a look.
// The copy itself is done by now, so whatever goes wrong here is only logged.
func reportCounts(ctx context.Context, downloader base.Downloader, counted *countingUploader, repo *repo_model.Repository, opts base.MigrateOptions) {
	asked := map[base.CountKind]bool{
		base.CountIssues: opts.Issues, base.CountPulls: opts.PullRequests, base.CountReleases: opts.Releases,
		base.CountComments: opts.Comments && opts.Issues && opts.PullRequests, base.CountReviews: opts.Comments && opts.PullRequests,
	}
	if retry, ok := downloader.(*base.RetryDownloader); ok {
		downloader = retry.Downloader
	}
	var rest *GithubDownloaderV3
	switch d := downloader.(type) {
	case *PlainGitDownloader:
		return // only the code, there is nothing to compare
	case *GithubGraphQLDownloader:
		rest = d.GithubDownloaderV3
	case *GithubDownloaderV3:
		rest = d
	}
	source := counted.source
	if rest != nil {
		rest.waitAndPickClient(ctx)
		if totals, err := GitHubTotals(ctx, rest.getClient(), rest.repoOwner, rest.repoName); err != nil {
			log.Warn("counting what GitHub has for %s: %v", repo.FullName(), err)
		} else {
			maps.Copy(source, totals)
		}
	}
	here, err := countHere(ctx, repo.ID)
	if err != nil {
		log.Error("counting what was migrated to %s: %v", repo.FullName(), err)
		return
	}
	var counts []base.SettingsCount
	for _, kind := range base.CountKinds {
		if asked[kind] {
			counts = append(counts, base.SettingsCount{Kind: kind, Source: source[kind], Here: here[kind]})
		}
	}
	notes, err := codeNotes(ctx, repo)
	if err != nil {
		log.Error("reading the workflows of %s: %v", repo.FullName(), err)
	}
	if len(counts) == 0 && len(notes) == 0 {
		return
	}
	if err := repo_model.UpdateMigrationReport(ctx, repo.ID, func(report *base.SettingsReport) {
		report.Counts, report.Notes = counts, append(report.Notes, notes...)
	}); err != nil {
		log.Error("saving the migration report of %s: %v", repo.FullName(), err)
	}
}

var (
	workflowToken    = regexp.MustCompile(`(?i)secrets\.GITHUB_TOKEN|github\.token\b`)
	workflowPlatform = regexp.MustCompile(`(?i)\b(?:macos-[\w.-]+|windows-[\w.-]+|[\w.-]*arm64[\w.-]*|linux/arm/v\d)`)
)

// codeNotes lists what in the default branch may act differently away from its source
func codeNotes(ctx context.Context, repo *repo_model.Repository) (notes []base.SettingsNote, err error) {
	large := make([]*git_model.LFSMetaObject, 0, 5)
	if err := db.GetEngine(ctx).Where("repository_id = ? AND size > ?", repo.ID, largeUpload).Desc("size").Limit(20).Find(&large); err != nil {
		return nil, err
	}
	for _, object := range large {
		notes = append(notes, base.SettingsNote{Kind: base.SettingsNoteLargeFile, Name: object.Oid[:12], Detail: fmt.Sprintf("%d MiB", object.Size/(1024*1024))})
	}
	if repo.IsEmpty {
		return notes, nil
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return notes, err
	}
	defer gitRepo.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if git.IsErrNotExist(err) {
		return notes, nil
	} else if err != nil {
		return notes, err
	}
	_, workflows, err := actions.ListWorkflows(ctx, gitRepo, commit)
	if err != nil {
		return notes, err
	}
	for _, entry := range workflows {
		content, err := actions.GetContentFromEntry(ctx, gitRepo, entry)
		if err != nil {
			return notes, err
		}
		if workflowToken.Match(content) {
			notes = append(notes, base.SettingsNote{Kind: base.SettingsNoteWorkflowToken, Name: entry.Name()})
		}
		platforms := workflowPlatform.FindAllString(strings.ToLower(string(content)), -1)
		slices.Sort(platforms)
		if platforms = slices.Compact(platforms); len(platforms) > 0 {
			notes = append(notes, base.SettingsNote{Kind: base.SettingsNoteWorkflowPlatform, Name: entry.Name(), Detail: strings.Join(platforms, ", ")})
		}
	}
	return notes, nil
}
