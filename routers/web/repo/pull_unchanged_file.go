// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/context/upload"
	"gitea.dev/services/gitdiff"
	user_service "gitea.dev/services/user"
)

const tplPullUnchangedFile templates.TplName = "repo/pulls/unchanged_file"

const maxUnchangedFileMatches = 50

type unchangedFileThread struct {
	Path     string
	Line     int64
	Comments issues_model.CommentList
}

// prepareUnchangedFileThreads lists the threads on files that the pull request doesn't change, or doesn't change any more
func prepareUnchangedFileThreads(ctx *context.Context, comments issues_model.CodeComments, tree *gitdiff.DiffTree) {
	changed := make(container.Set[string], len(tree.Files))
	for _, f := range tree.Files {
		changed.AddMultiple(f.HeadPath, f.BasePath)
	}
	var threads []unchangedFileThread
	for path, lines := range comments {
		if changed.Contains(path) {
			continue
		}
		for line, thread := range lines {
			threads = append(threads, unchangedFileThread{Path: path, Line: max(line, -line), Comments: thread})
		}
	}
	slices.SortFunc(threads, func(a, b unchangedFileThread) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
	})
	ctx.Data["UnchangedFileThreads"] = threads
	ctx.Data["CanCommentOnUnchangedFile"] = ctx.IsSigned && !ctx.Repo.Repository.IsArchived && ctx.Repo.Permission.CanRead(unit.TypeCode)
}

// ViewPullUnchangedFile shows a file at the head of the pull request, to comment on code the pull request leaves alone
func ViewPullUnchangedFile(ctx *context.Context) {
	ctx.Data["PageIsPullList"] = true
	ctx.Data["PageIsPullFiles"] = true
	if !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		ctx.NotFound()
		return
	}
	issue, ok := getPullInfo(ctx)
	if !ok {
		return
	}
	prViewInfo := newPullRequestViewInfo()
	prViewInfo.preparePage(ctx, issue)
	if ctx.Written() {
		return
	}
	compare := &prViewInfo.CompareInfo
	if compare.HeadCommitID == "" {
		ctx.NotFound()
		return
	}
	gitRepo := ctx.Repo.GitRepo
	head, err := gitRepo.GetCommit(ctx, compare.HeadCommitID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	changedFiles, err := gitRepo.GetFilesChangedBetween(ctx, compare.CompareBase, compare.HeadCommitID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	path := util.PathJoinRel(strings.TrimSpace(ctx.FormString("path")))
	ctx.Data["UnchangedPath"] = path
	if slices.Contains(changedFiles, path) {
		ctx.Redirect(issue.Link() + "/files#diff-" + git.HashFilePathForWebUI(path))
		return
	}
	if path != "" {
		diff, err := gitdiff.GetUnchangedFile(ctx, gitRepo, head, path)
		switch {
		case err == nil:
			prepareUnchangedFileDiff(ctx, issue, compare.HeadCommitID, diff)
			if ctx.Written() {
				return
			}
		case errors.Is(err, gitdiff.ErrFileNotShown):
			ctx.Data["UnchangedFileNotShown"] = true
		case git.IsErrNotExist(err):
			matches, err := findUnchangedFiles(ctx, gitRepo, head, changedFiles, path)
			if err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			ctx.Data["UnchangedFileMatches"] = matches
			ctx.Data["NoUnchangedFileMatches"] = len(matches) == 0
		default:
			ctx.ServerErrorAuto(err)
			return
		}
	}
	ctx.HTML(http.StatusOK, tplPullUnchangedFile)
}

func findUnchangedFiles(ctx *context.Context, gitRepo *git.Repository, head *git.Commit, changedFiles []string, query string) ([]string, error) {
	entries, _, err := head.Tree().ListEntriesRecursiveFast(ctx, gitRepo)
	if err != nil {
		return nil, err
	}
	changed, query := container.SetOf(changedFiles...), strings.ToLower(query)
	var matches []string
	for _, entry := range entries {
		if entry.IsDir() || entry.IsSubModule() || changed.Contains(entry.Name()) || !strings.Contains(strings.ToLower(entry.Name()), query) {
			continue
		}
		if matches = append(matches, entry.Name()); len(matches) == maxUnchangedFileMatches {
			break
		}
	}
	return matches, nil
}

func prepareUnchangedFileDiff(ctx *context.Context, issue *issues_model.Issue, headCommitID string, diff *gitdiff.Diff) {
	if err := diff.LoadComments(ctx, issue, ctx.Doer, GetShowOutdatedComments(ctx)); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	var err error
	if ctx.Data["CanMarkConversation"], err = issues_model.CanMarkConversation(ctx, issue, ctx.Doer, ctx.Repo.Permission); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Diff"] = diff
	ctx.Data["AfterCommitID"] = headCommitID
	ctx.Data["ReviewCommitID"] = headCommitID
	data := &gitdiff.DiffBlobExcerptData{BaseLink: ctx.Repo.RepoLink + "/blob_excerpt", DiffStyle: gitdiff.DiffStyleUnified, AfterCommitID: headCommitID}
	if !ctx.Repo.Repository.IsArchived {
		data.PullIssueIndex = issue.Index // shows the comment buttons
	}
	ctx.Data["DiffBlobExcerptData"] = data
	ctx.Data["IsIssuePoster"] = ctx.Doer != nil && issue.IsPoster(ctx.Doer.ID)
	ctx.Data["HasIssuesOrPullsWritePermission"] = ctx.Repo.Permission.CanWriteIssuesOrPulls(issue.IsPull)
	ctx.Data["AllowedIssueReactions"] = setting.UI.Reactions
	ctx.Data["CanBlockUser"] = func(blocker, blockee *user_model.User) bool {
		return user_service.CanBlockUser(ctx, ctx.Doer, blocker, blockee)
	}
	upload.AddUploadContext(ctx, "comment")
}
