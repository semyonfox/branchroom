// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/findings"
	"gitea.dev/services/gitdiff"
)

const maxShownFindings = 100 // per source, the API has the rest

type findingItem struct {
	*branchroom_model.Finding
	Link string
}

type findingFile struct {
	Path  string
	Items []*findingItem
}

// findingGroup is everything one bot reported
type findingGroup struct {
	Source    string
	Reporter  *user_model.User
	Outdated  string // the commit, when it isn't the one shown
	NumOpen   int
	NumHidden int
	Files     []*findingFile
	Dismissed []*findingItem
}

// lineFindings is what the diff templates look up for each line
type lineFindings map[string][]*branchroom_model.Finding

func lineFindingKey(path string, line int) string { return fmt.Sprintf("%d:%s", line, path) }

func (l lineFindings) At(path string, line int) []*branchroom_model.Finding {
	if line == 0 {
		return nil
	}
	return l[lineFindingKey(path, line)]
}

// preparePullFindings puts the findings on the changed lines, and with panel also in one list per source
func preparePullFindings(ctx *context.Context, pr *issues_model.PullRequest, diff *gitdiff.Diff, afterCommitID string, panel bool) error {
	if !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		return nil
	}
	scans, found, err := findings.ForRef(ctx, ctx.Repo.Repository.ID, pr.GetGitHeadRefName())
	if err != nil || len(scans) == 0 {
		return err
	}

	changed := make(map[string]string) // line key to its anchor
	for _, file := range diff.Files {
		for _, section := range file.Sections {
			for _, line := range section.Lines {
				if line.RightIdx > 0 && !line.IsDiffLineSection() {
					changed[lineFindingKey(file.Name, line.RightIdx)] = fmt.Sprintf("#diff-%sR%d", file.NameHash, line.RightIdx)
				}
			}
		}
	}

	type groupKey struct {
		source   string
		reporter int64
	}
	lines := make(lineFindings)
	groups := make(map[groupKey]*findingGroup)
	var ordered []*findingGroup
	for _, scan := range scans {
		key := groupKey{scan.Source, scan.ReporterID}
		if groups[key] != nil {
			continue
		}
		_, reporter, err := user_model.GetPossibleUserByID(ctx, scan.ReporterID)
		if err != nil {
			return err
		}
		groups[key] = &findingGroup{Source: scan.Source, Reporter: reporter}
		if scan.HeadSHA != afterCommitID {
			groups[key].Outdated = scan.HeadSHA
		}
		ordered = append(ordered, groups[key])
	}
	for _, f := range found {
		if f.OnBase {
			continue
		}
		anchor := changed[lineFindingKey(f.Path, f.Line)]
		item := &findingItem{Finding: f}
		switch {
		case anchor != "" && f.Scan.HeadSHA == afterCommitID:
			item.Link = anchor
		case f.Path != "":
			item.Link = fmt.Sprintf("%s/src/commit/%s/%s", ctx.Repo.RepoLink, f.Scan.HeadSHA, util.PathEscapeSegments(f.Path))
			if f.Line > 0 {
				item.Link += fmt.Sprintf("#L%d", f.Line)
			}
		}
		group := groups[groupKey{f.Scan.Source, f.Scan.ReporterID}]
		if f.State == branchroom_model.FindingDismissed {
			if len(group.Dismissed) < maxShownFindings {
				group.Dismissed = append(group.Dismissed, item)
			}
			continue
		}
		if f.Scan.HeadSHA == afterCommitID {
			key := lineFindingKey(f.Path, f.Line)
			lines[key] = append(lines[key], f)
		}
		group.NumOpen++
		if group.NumOpen > maxShownFindings {
			group.NumHidden++
			continue
		}
		var file *findingFile
		for _, other := range group.Files {
			if other.Path == f.Path {
				file = other
			}
		}
		if file == nil {
			file = &findingFile{Path: f.Path}
			group.Files = append(group.Files, file)
		}
		file.Items = append(file.Items, item)
	}
	if len(lines) > 0 {
		ctx.Data["LineFindings"] = lines
	}
	ctx.Data["CanDismissFindings"] = ctx.Repo.Permission.CanWrite(unit.TypeCode) && !ctx.Repo.Repository.IsArchived
	if panel {
		ctx.Data["FindingGroups"] = ordered
	}
	return nil
}

// EditPullFinding dismisses a finding of the pull request or opens it again
func EditPullFinding(ctx *context.Context) {
	issue, ok := getPullInfo(ctx)
	if !ok {
		return
	}
	f, err := branchroom_model.GetFinding(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if f == nil || git.RefName(f.Scan.Ref) != git.RefName(issue.PullRequest.GetGitHeadRefName()) {
		ctx.NotFound()
		return
	}
	if _, err := findings.SetDismissed(ctx, ctx.Repo.Repository, ctx.Doer, f.ID, ctx.PathParam("action") == "dismiss"); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.JSONRedirect("")
}
