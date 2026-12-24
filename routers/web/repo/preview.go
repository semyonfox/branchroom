// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"

	actions_model "gitea.dev/models/actions"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	"gitea.dev/services/context"
	"gitea.dev/services/preview"
)

type pullPreview struct {
	*actions_model.Preview // nil until the first one is started

	BeforeHost, AfterHost string // shown next to the links, a pull request's code could point them anywhere
	SignInURL             string
	RunLink               string
	StartHead             string // set when the reader may start a preview of this commit
	CanStop, CanRetryStop bool
}

func (p *pullPreview) IsState(state string) bool {
	return p.Preview != nil && string(p.State) == state
}

func urlHost(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return u.Host
}

func (prInfo *pullRequestViewInfo) preparePreview(ctx *context.Context, pull *issues_model.PullRequest) {
	record, err := actions_model.GetPreviewByPullID(ctx, pull.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	closed := pull.HasMerged || pull.Issue.IsClosed
	if closed && (record == nil || record.State == actions_model.PreviewStopped) {
		return
	}
	data := &pullPreview{Preview: record}
	canRun := ctx.Repo.Permission.CanWrite(unit.TypeActions) && !ctx.Repo.Repository.IsArchived
	if record == nil {
		if !canRun {
			return
		}
		configured, err := preview.IsConfigured(ctx, ctx.Repo.Repository, ctx.Repo.GitRepo)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if !configured {
			return
		}
	} else {
		data.BeforeHost, data.AfterHost = urlHost(record.BeforeURL), urlHost(record.AfterURL)
		if ctx.IsSigned {
			if data.SignInURL, err = preview.LoginURL(record); err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
		}
		runID := record.StartRunID
		if record.State == actions_model.PreviewStopping || record.State == actions_model.PreviewStopFailed {
			runID = record.StopRunID
		}
		if runID != 0 && ctx.Repo.Permission.CanRead(unit.TypeActions) {
			run := &actions_model.ActionRun{ID: runID, RepoID: ctx.Repo.Repository.ID, Repo: ctx.Repo.Repository}
			data.RunLink = run.Link()
		}
		if record.State == actions_model.PreviewStarting || record.State == actions_model.PreviewStopping {
			prInfo.MergeBoxData.ReloadingInterval = 10000
		}
		data.CanStop = canRun && record.IsUp()
		data.CanRetryStop = canRun && record.State == actions_model.PreviewStopFailed
	}
	if canRun && !closed && (record == nil || record.State == actions_model.PreviewStopped || record.State == actions_model.PreviewFailed) {
		data.StartHead = prInfo.CompareInfo.HeadCommitID
	}
	ctx.Data["PullPreview"] = data
}

func StartPreview(ctx *context.Context) {
	issue, ok := getPullInfo(ctx)
	if !ok {
		return
	}
	if err := preview.Start(ctx, ctx.Doer, issue.PullRequest, ctx.FormString("head")); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.JSONRedirect(issue.Link())
}

func StopPreview(ctx *context.Context) {
	issue, ok := getPullInfo(ctx)
	if !ok {
		return
	}
	if err := preview.Stop(ctx, issue.PullRequest); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.JSONRedirect(issue.Link())
}
