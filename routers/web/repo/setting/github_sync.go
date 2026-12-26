// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/githubsync"
)

const tplGitHubSync templates.TplName = "repo/settings/github_sync"

func prepareGitHubSync(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("repo.settings.github_sync")
	ctx.Data["PageIsSettingsGitHubSync"] = true
	repo := ctx.Repo.Repository
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["GitHubSyncModes"] = []string{string(repo_model.GitHubSyncWork), string(repo_model.GitHubSyncFollow), string(repo_model.GitHubSyncCode), string(repo_model.GitHubSyncAll)}
	ctx.Data["GitHubSync"] = s
	ctx.Data["Connected"] = s.Connected()
	ctx.Data["GitHubURL"] = githubsync.GitBaseURL
	ctx.Data["FormRepository"], ctx.Data["FormMode"] = "", string(repo_model.GitHubSyncWork)
	if s != nil {
		ctx.Data["FormRepository"] = s.FullName()
	}
	ctx.Data["WebhookURL"] = setting.AppURL + "api/github/" + url.PathEscape(repo.OwnerName) + "/" + url.PathEscape(repo.Name)
	ctx.Data["CanSwitch"] = s != nil && (s.Mode.OwnsMerges() || !s.Connected() && !repo.IsMirror)
	if s.Connected() {
		refs, err := repo_model.FindGitHubSyncRefs(ctx, repo.ID)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		stopped := make([]*repo_model.GitHubSyncRef, 0, len(refs))
		for _, ref := range refs {
			if ref.Problem != "" {
				stopped = append(stopped, ref)
			}
		}
		ctx.Data["StoppedRefs"] = stopped
		if ctx.Data["SyncRunning"] = githubsync.Running(repo.ID); !s.Imported {
			copied, err := repo_model.CountGitHubSyncItems(ctx, repo.ID, repo_model.GitHubItemIssue)
			if err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			ctx.Data["SyncCopied"] = copied
		}
		if s.PausedUntil > timeutil.TimeStampNow() {
			ctx.Data["PausedUntil"] = s.PausedUntil
		}
		if s.LastError != "" {
			ctx.Data["Problems"] = strings.Split(s.LastError, "\n")
		}
	}
}

func GitHubSync(ctx *context.Context) {
	if !setting.Mirror.Enabled {
		ctx.NotFound()
		return
	}
	prepareGitHubSync(ctx)
	if ctx.Written() {
		return
	}
	ctx.HTML(http.StatusOK, tplGitHubSync)
}

func parseGitHubSyncMode(value string) (repo_model.GitHubSyncMode, bool) {
	switch mode := repo_model.GitHubSyncMode(value); mode {
	case repo_model.GitHubSyncWork, repo_model.GitHubSyncFollow, repo_model.GitHubSyncCode, repo_model.GitHubSyncAll:
		return mode, true
	}
	return "", false
}

// flashGitHubSyncError shows what the person can act on, the service never puts the token in an error
func flashGitHubSyncError(ctx *context.Context, err error, current bool) {
	msg, translated := util.ErrorTranslateHTML(err, ctx.Locale)
	switch {
	case translated:
		ctx.Flash.Error(msg, current)
	case errors.Is(err, util.ErrInvalidArgument), errors.Is(err, util.ErrPermissionDenied),
		errors.Is(err, githubsync.ErrTokenRejected), errors.Is(err, githubsync.ErrNotFound), errors.Is(err, githubsync.ErrForbidden), errors.Is(err, githubsync.ErrUnavailable):
		ctx.Flash.Error(ctx.Tr("repo.settings.github_sync.failed", err.Error()), current)
	default:
		ctx.ServerErrorAuto(err)
	}
}

func gitHubSyncError(ctx *context.Context, err error) {
	flashGitHubSyncError(ctx, err, false)
	if !ctx.Written() {
		ctx.Redirect(ctx.Link)
	}
}

func GitHubSyncPost(ctx *context.Context) {
	if !setting.Mirror.Enabled {
		ctx.NotFound()
		return
	}
	repo := ctx.Repo.Repository
	link := ctx.Repo.RepoLink + "/settings/github_sync"
	switch ctx.FormString("action") {
	case "connect":
		mode, ok := parseGitHubSyncMode(ctx.FormString("mode"))
		if !ok {
			ctx.HTTPError(http.StatusBadRequest)
			return
		}
		secret, err := githubsync.Connect(ctx, ctx.Doer, repo, githubsync.ConnectOptions{
			Repository: ctx.FormString("github_repository"), Token: ctx.FormString("token"), Mode: mode,
		})
		if err != nil {
			flashGitHubSyncError(ctx, err, true)
			if !ctx.Written() {
				prepareGitHubSync(ctx)
			}
			if !ctx.Written() { // what was typed stays, a mode that jumps back would connect differently than asked
				ctx.Data["FormRepository"], ctx.Data["FormMode"] = ctx.FormString("github_repository"), string(mode)
				ctx.HTML(http.StatusOK, tplGitHubSync)
			}
			return
		}
		if secret == "" { // only the token is new
			ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
			break
		}
		// the secret is shown in this response only, it is never stored in a cookie or a redirect
		prepareGitHubSync(ctx)
		if ctx.Written() {
			return
		}
		ctx.Data["WebhookSecret"] = secret
		ctx.HTML(http.StatusOK, tplGitHubSync)
		return
	case "mode":
		mode, ok := parseGitHubSyncMode(ctx.FormString("mode"))
		if !ok {
			ctx.HTTPError(http.StatusBadRequest)
			return
		}
		if err := githubsync.SetMode(ctx, repo, mode); err != nil {
			gitHubSyncError(ctx, err)
			return
		}
		ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	case "sync":
		githubsync.RequestSync(repo.ID)
		ctx.Flash.Info(ctx.Tr("repo.settings.github_sync.queued"))
	case "drop_local":
		if err := githubsync.DropLocal(ctx, repo, ctx.FormString("ref"), ctx.FormString("commit")); err != nil {
			gitHubSyncError(ctx, err)
			return
		}
		ctx.Flash.Info(ctx.Tr("repo.settings.github_sync.queued"))
	case "disconnect":
		if err := githubsync.Disconnect(ctx, repo); err != nil {
			gitHubSyncError(ctx, err)
			return
		}
		ctx.Flash.Success(ctx.Tr("repo.settings.github_sync.disconnected"))
	default:
		ctx.NotFound()
		return
	}
	ctx.Redirect(link)
}
