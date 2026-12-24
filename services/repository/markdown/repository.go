// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package markdown

import (
	"context"
	"fmt"
	"strings"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/git"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

const maxDocumentBytes = 64 * 1024

var escape = strings.NewReplacer(
	"\\", "\\\\", "[", "\\[", "]", "\\]", "&", "&amp;", "<", "&lt;", ">", "&gt;",
	"`", "\\`", "*", "\\*", "_", "\\_", "\r", " ", "\n", " ",
)

func text(s string) string {
	return escape.Replace(strings.ToValidUTF8(s, "�"))
}

func bounded(s, source string) string {
	if len(s) <= maxDocumentBytes {
		return s
	}
	note := "\n\n[Truncated. Continue on Cearta](" + source + ")\n"
	return util.TruncateStringBytes(s, maxDocumentBytes-len(note)) + note
}

func Repository(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, perm *access_model.Permission) (string, error) {
	var out strings.Builder
	base := repo.HTMLURL(ctx)
	fmt.Fprintf(&out, "# %s\n\n", text(repo.FullName()))
	if repo.Description != "" {
		fmt.Fprintf(&out, "> %s\n\n", text(repo.Description))
	}
	fmt.Fprintf(&out, "[Repository](%s) · [MCP](%s)\n\n", base, httplib.MakeAbsoluteURL(ctx, setting.AppSubURL+"/api/mcp"))
	if perm.CanRead(unit.TypeIssues) {
		fmt.Fprintf(&out, "- [Open issues](%s/issues.md)\n", base)
	}
	if perm.CanRead(unit.TypePullRequests) && repo.CanEnablePulls() {
		fmt.Fprintf(&out, "- [Open pull requests](%s/pulls.md)\n", base)
	}
	if repo.IsEmpty {
		out.WriteString("\nNo commits yet.\n")
		return out.String(), nil
	}
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&out, "\n## %s at %s\n\n", text(repo.DefaultBranch), commit.ID)
	fmt.Fprintf(&out, "[Source tree](%s/src.md/commit/%s) · [History](%s/commits/branch/%s)\n\n", base, commit.ID, base, util.PathEscapeSegments(repo.DefaultBranch))
	return directory(ctx, &out, gitRepo, commit.Tree(), base, "/commit/"+commit.ID.String(), 0)
}

func OpenWork(ctx context.Context, repo *repo_model.Repository, pulls bool, before int64, showIndex bool) (string, error) {
	const pageSize = 25
	items, err := issues_model.FindOpenIssueSummaries(ctx, repo.ID, pulls, before, pageSize+1)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	label, path := "issues", "issues"
	if pulls {
		label, path = "pull requests", "pulls"
	}
	base := repo.HTMLURL(ctx)
	fmt.Fprintf(&out, "# Open %s in %s\n\n", label, text(repo.FullName()))
	if showIndex {
		fmt.Fprintf(&out, "[Repository index](%s/llms.txt)\n\n", base)
	}
	if len(items) == 0 {
		fmt.Fprintf(&out, "No more open %s.\n", label)
	}
	for i, item := range items {
		if i == pageSize {
			fmt.Fprintf(&out, "\n[Older %s](%s/%s.md?before=%d)\n", label, base, path, items[i-1].Index)
			break
		}
		item.Repo = repo
		fmt.Fprintf(&out, "- [#%d %s](%s.md)", item.Index, text(item.Title), item.HTMLURL(ctx))
		if item.IsPull && issues_model.HasWorkInProgressPrefix(item.Title) {
			out.WriteString(" (draft)")
		}
		if item.Priority != issues_model.PriorityNone {
			fmt.Fprintf(&out, " (%s priority)", item.PriorityName())
		}
		out.WriteByte('\n')
	}
	return bounded(out.String(), base+"/"+path), nil
}
