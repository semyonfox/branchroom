// Copyright 2025 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	goctx "context"
	"errors"
	"net/http"
	"sync"

	activities_model "gitea.dev/models/activities"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/handover"
	inbox_service "gitea.dev/services/inbox"
)

// StopwatchTmplInfo is a view on a stopwatch specifically for template rendering
type StopwatchTmplInfo struct {
	IssueLink  string
	RepoSlug   string
	IssueIndex int64
	Seconds    int64
}

func getActiveStopwatch(ctx *context.Context) *StopwatchTmplInfo {
	if ctx.Doer == nil {
		return nil
	}

	_, sw, issue, err := issues_model.HasUserStopwatch(ctx, ctx.Doer.ID)
	if err != nil {
		if !errors.Is(err, goctx.Canceled) {
			log.Error("Unable to HasUserStopwatch for user:%-v: %v", ctx.Doer, err)
		}
		return nil
	}

	if sw == nil || sw.ID == 0 {
		return nil
	}

	// it may have started before access to the repository ended
	if perm, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, ctx.Doer); err != nil || !perm.CanReadIssuesOrPulls(issue.IsPull) {
		return nil
	}

	return &StopwatchTmplInfo{
		issue.Link(),
		issue.Repo.FullName(),
		issue.Index,
		sw.Seconds() + 1, // ensure time is never zero in ui
	}
}

func notificationUnreadCount(ctx *context.Context) int64 {
	if ctx.Doer == nil {
		return 0
	}
	count, err := db.Count[activities_model.Notification](ctx, activities_model.FindNotificationOptions{
		UserID: ctx.Doer.ID,
		Status: []activities_model.NotificationStatus{activities_model.NotificationStatusUnread},
	})
	if err != nil {
		if !errors.Is(err, goctx.Canceled) {
			log.Error("Unable to find notification for user:%-v: %v", ctx.Doer, err)
		}
		return 0
	}
	return count
}

func inboxNeedsCount(ctx *context.Context) int {
	if ctx.Doer == nil {
		return 0
	}
	count, err := inbox_service.GetNeedsCount(ctx, ctx.Doer)
	if err != nil {
		if !errors.Is(err, goctx.Canceled) {
			log.Error("Unable to count inbox items for user:%-v: %v", ctx.Doer, err)
		}
		return 0
	}
	return count
}

type pageGlobalDataType struct {
	IsSigned    bool
	IsSiteAdmin bool

	CodeSearchEnabled bool

	GetNotificationUnreadCount func() int64
	GetInboxNeedsCount         func() int
	GetActiveStopwatch         func() *StopwatchTmplInfo

	HandoverClaim        *handover.Relation
	GetHandoversToDecide func() int
}

func handoversToDecide(ctx *context.Context) (count int) {
	if ctx.Doer == nil || !ctx.Doer.IsAdmin {
		return 0
	}
	claims, err := handover.FindClaims(ctx)
	if err != nil {
		log.Error("handoversToDecide: %v", err)
		return 0
	}
	for _, claim := range claims {
		if !claim.IsReady() {
			continue
		}
		if ok, err := handover.CanDecide(ctx, ctx.Doer, claim); err != nil {
			log.Error("handoversToDecide: %v", err)
		} else if ok {
			count++
		}
	}
	return count
}

// openHandoverClaim finds a claim on the visitor's own repositories. Opening a page also shows that the owner is still around
func openHandoverClaim(ctx *context.Context) *handover.Relation {
	if ctx.Doer == nil || !ctx.Doer.IsIndividual() || context.IsDoerSessionImpersonated(ctx.Session) {
		return nil
	}
	claim, err := handover.GetRelation(ctx, ctx.Doer.ID)
	if err != nil || !claim.IsClaimed() {
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			log.Error("openHandoverClaim: %v", err)
		}
		return nil
	}
	// Git jobs, scripts and polling on an open tab run on after a person is gone. Browsers leave the header out on plain HTTP
	if _, hasToken := user_model.GetDoerTokenScope(ctx.Doer); hasToken || ctx.IsBasicAuth {
		return claim
	}
	if mode := ctx.Req.Header.Get("Sec-Fetch-Mode"); ctx.Req.Method == http.MethodGet && (mode == "navigate" || mode == "") {
		if err := claim.SeeOwner(ctx); err != nil {
			log.Error("openHandoverClaim: %v", err)
		}
	}
	return claim
}

func PageGlobalData(ctx *context.Context) {
	var data pageGlobalDataType
	data.IsSigned = ctx.Doer != nil
	data.IsSiteAdmin = ctx.Doer != nil && ctx.Doer.IsAdmin
	data.CodeSearchEnabled = setting.Indexer.RepoIndexerEnabled && !setting.Service.Explore.DisableCodePage && !unit.TypeCode.UnitGlobalDisabled()
	data.GetNotificationUnreadCount = sync.OnceValue(func() int64 { return notificationUnreadCount(ctx) })
	data.GetInboxNeedsCount = sync.OnceValue(func() int { return inboxNeedsCount(ctx) })
	data.GetActiveStopwatch = sync.OnceValue(func() *StopwatchTmplInfo { return getActiveStopwatch(ctx) })
	data.HandoverClaim = openHandoverClaim(ctx)
	data.GetHandoversToDecide = sync.OnceValue(func() int { return handoversToDecide(ctx) })
	ctx.Data["PageGlobalData"] = data
}
