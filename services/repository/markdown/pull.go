// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package markdown

import (
	"context"
	"fmt"
	"strings"

	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	pull_service "gitea.dev/services/pull"
)

func Readiness(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) (string, error) {
	pull_service.StartPullRequestCheckOnView(ctx, pr)
	r, err := pull_service.GetReadiness(ctx, pr)
	if err != nil {
		return "", err
	}
	line, err := pull_service.GetStatusLine(ctx, doer, pr, r)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	base := pr.Issue.HTMLURL(ctx)
	fmt.Fprintf(&out, "# Readiness for [#%d](%s.md)\n\n%s\n\n", pr.Index, base, text(line.English()))
	fmt.Fprintf(&out, "- Target branch: %s\n", text(pr.BaseBranch))
	fmt.Fprintf(&out, "- Head SHA: %s\n- Ready: %t\n- Draft: %t\n", r.HeadSHA, len(r.Blockers) == 0, r.Draft)
	if r.ChecksState != "" {
		fmt.Fprintf(&out, "- Checks: %s\n", r.ChecksState)
	}
	if r.ReviewDecision != "" {
		fmt.Fprintf(&out, "- Review: %s\n", r.ReviewDecision)
	}
	for _, blocker := range r.Blockers {
		fmt.Fprintf(&out, "- Blocker: %s\n", blocker)
	}
	fmt.Fprintf(&out, "- Fingerprint: %s\n\nReadiness applies to the current target. Check the [stack](%s/stack.md) for merge order. Merge permissions are checked separately.\n", r.Fingerprint, base)
	return out.String(), nil
}

func writeStackNext(out *strings.Builder, stack pull_service.Stack) {
	switch next := stack.Next; {
	case stack.Partial:
		out.WriteString("Stack incomplete. Check the branch relationships before merging.\n")
	case next == nil:
		out.WriteString("No open stack for this pull request.\n")
	case next.Action == api.StackWait:
		fmt.Fprintf(out, "The target branch of #%d was deleted. Refresh once the pull request has updated.\n", next.Index)
	case next.Action == api.StackRebase:
		fmt.Fprintf(out, "#%d still includes the original commits from #%d. Rebase the remaining changes onto %s and review the diff.\n", next.Index, next.MergedIndex, text(next.Base))
	case next.Action == api.StackRetarget:
		fmt.Fprintf(out, "#%d merged. Change the target of #%d to %s, then review the updated diff and checks.\n", next.MergedIndex, next.Index, text(next.Base))
	default:
		fmt.Fprintf(out, "Review #%d first for %s. Each layer's checks apply to its current target.\n", next.Index, text(next.Base))
	}
}

func Stack(ctx context.Context, pr *issues_model.PullRequest) (string, error) {
	stack, err := pull_service.GetStack(ctx, pr.BaseRepo, pr)
	if err != nil {
		return "", err
	}
	layers, err := pull_service.ReviewStack(ctx, stack.Layers)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	source := pr.Issue.HTMLURL(ctx) + "/stack"
	fmt.Fprintf(&out, "# [Pull request stack for #%d](%s)\n\n", pr.Index, source)
	writeStackNext(&out, stack)
	for _, layer := range layers {
		fmt.Fprintf(&out, "\n## [#%d %s](%s.md)\n\n", layer.Index, text(layer.Title), layer.HTMLURL)
		fmt.Fprintf(&out, "- %s → %s\n", text(layer.Head), text(layer.Base))
		if layer.DependsOn != 0 {
			fmt.Fprintf(&out, "- Depends on #%d\n", layer.DependsOn)
		}
		writeStackStatus(&out, layer)
		fmt.Fprintf(&out, "- [Readiness](%s/readiness.md) · [Diff](%s/diff.md)\n", layer.HTMLURL, layer.HTMLURL)
	}
	return bounded(out.String(), source), nil
}

func writeStackStatus(out *strings.Builder, layer api.PullRequestStackLayer) {
	if layer.HeadSHA != "" {
		fmt.Fprintf(out, "- Head SHA: %s\n", layer.HeadSHA)
	}
	if layer.ChecksState != "" {
		fmt.Fprintf(out, "- Checks: %s\n", layer.ChecksState)
	}
	if layer.ReviewDecision != "" {
		fmt.Fprintf(out, "- Review: %s\n", layer.ReviewDecision)
	}
	for _, blocker := range layer.Blockers {
		fmt.Fprintf(out, "- Blocker: %s\n", blocker)
	}
}

type diffPreview struct {
	buf strings.Builder
}

func (d *diffPreview) Write(p []byte) (int, error) {
	left := maxDocumentBytes + 1 - d.buf.Len()
	d.buf.Write(p[:min(left, len(p))])
	return len(p), nil
}

func Diff(ctx context.Context, pr *issues_model.PullRequest) (string, error) {
	var preview diffPreview
	if err := pull_service.DownloadDiffOrPatch(ctx, pr, &preview, false, false); err != nil {
		return "", err
	}
	var out strings.Builder
	base := pr.Issue.HTMLURL(ctx)
	raw := fmt.Sprintf("%s/pulls/%d.diff", pr.BaseRepo.APIURL(ctx), pr.Index)
	fmt.Fprintf(&out, "# Diff for [#%d](%s.md)\n\n[Full raw diff](%s.diff) · [API download](%s)\n\n", pr.Index, base, base, raw)
	writeBody(&out, preview.buf.String(), maxDocumentBytes)
	return bounded(out.String(), raw), nil
}
