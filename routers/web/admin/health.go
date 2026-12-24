// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"net/http"

	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	"gitea.dev/services/health"
)

const (
	tplHealth     templates.TplName = "admin/health"
	tplHealthRows templates.TplName = "admin/health_rows"
)

// Health shows what needs attention on this site, with the next action
func Health(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("admin.health")
	ctx.Data["PageIsAdminHealth"] = true
	ctx.Data["HealthRows"] = health.Check(ctx, ctx.Locale)
	ctx.Data["HealthLimits"] = health.Limits(ctx.Locale)
	ctx.HTML(http.StatusOK, tplHealth)
}

func HealthRows(ctx *context.Context) {
	ctx.Data["HealthRows"] = health.Check(ctx, ctx.Locale)
	ctx.HTML(http.StatusOK, tplHealthRows)
}
