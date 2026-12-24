// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/container"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	inbox_service "gitea.dev/services/inbox"
)

// Inbox shows one view of the inbox. Home shows what needs the user together with the rest, so without a view it goes there
func Inbox(ctx *context.Context) {
	view := ctx.FormString("view")
	if view == "" {
		ctx.Redirect(setting.AppSubURL + "/")
		return
	}
	renderInbox(ctx, view)
}

func renderInbox(ctx *context.Context, view string) {
	if ctx.DoerNeedTwoFactorAuth() {
		ctx.Redirect(setting.AppSubURL + "/")
		return
	}
	result, err := inbox_service.GetView(ctx, ctx.Locale, ctx.Doer, view)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if err := prepareInboxItems(ctx, result); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["PageIsDashboard"] = true
	ctx.Data["Title"] = ctx.Locale.TrString("inbox.title")
	ctx.Data["Inbox"] = result
	ctx.Data["InboxView"] = view
	ctx.Data["InboxViews"] = inbox_service.Views
	ctx.HTML(http.StatusOK, templates.TplName("user/inbox/page"))
}

// prepareInboxItems replaces what only programs should read: the generated names of private areas, and questions sent as issues
func prepareInboxItems(ctx *context.Context, result *api.Inbox) error {
	names := map[string]string{}
	var issues issues_model.IssueList
	for _, group := range result.Groups {
		for i := range group.Items {
			item := &group.Items[i]
			if item.Kind == "issue" {
				issues = append(issues, &issues_model.Issue{ID: item.ID})
			}
			owner, name, _ := strings.Cut(item.Repo, "/")
			if owner != repo_model.PrivateAreaOwner {
				continue
			}
			if names[name] == "" {
				repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
				if err != nil {
					return err
				}
				if names[name], err = repo.ShownName(ctx); err != nil {
					return err
				}
			}
			item.Repo = names[name]
		}
	}
	if err := issues.LoadQuestions(ctx); err != nil {
		return err
	}
	questions := container.Set[int64]{}
	for _, issue := range issues {
		if issue.Question != nil {
			questions.Add(issue.ID)
		}
	}
	for _, group := range result.Groups {
		for i := range group.Items {
			if group.Items[i].Kind == "issue" && questions.Contains(group.Items[i].ID) {
				group.Items[i].Kind = "question"
			}
		}
	}
	return nil
}

func InboxAction(ctx *context.Context) {
	if err := ctx.Req.ParseForm(); err != nil {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	view := ctx.FormString("view")
	// on Home the same item can be in two sections
	ids := slices.Compact(slices.Sorted(slices.Values(ctx.Req.PostForm["items"])))
	if len(ids) == 0 || len(ids) > 100 {
		ctx.Flash.Error(ctx.Locale.TrString("inbox.select_items"))
		ctx.Redirect(string(templates.QueryBuild(setting.AppSubURL+"/inbox", "view", view)))
		return
	}
	opts := api.InboxStateOptions{Action: ctx.FormString("action"), Reason: ctx.FormString("reason")}
	if rawPriority := ctx.FormString("priority"); rawPriority != "" {
		if p, ok := issues_model.ParsePriority(rawPriority); ok {
			opts.Priority = &p
		}
	}
	for _, raw := range ids {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			ctx.HTTPError(http.StatusBadRequest)
			return
		}
		opts.Items = append(opts.Items, id)
	}
	ctx.Data["InboxResults"] = inbox_service.Apply(ctx, ctx.Locale, ctx.Doer, opts)
	if view == "" {
		Home(ctx)
		return
	}
	renderInbox(ctx, view)
}

// ADR-0001
func InboxNext(ctx *context.Context) {
	view, skipped := inbox_service.ParseQueueCookie(ctx.GetSiteCookie(inbox_service.QueueCookie))
	if v := ctx.FormString("view"); v != "" && v != view {
		view, skipped = v, nil
	}
	if view == "" {
		view = "needs"
	}
	back := setting.AppSubURL + "/inbox?view=" + url.QueryEscape(view)
	if ctx.FormBool("exit") {
		ctx.DeleteSiteCookie(inbox_service.QueueCookie)
		ctx.Redirect(back)
		return
	}
	items, found, err := inbox_service.Queue(ctx, ctx.Locale, ctx.Doer, view)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if !found {
		ctx.NotFound()
		return
	}
	from, to := ctx.FormInt64("from"), ctx.FormInt64("to")
	if from > 0 {
		// skipped, or acted on but still waiting (approved, not merged): either way it goes to the back
		skipped = append(slices.DeleteFunc(skipped, func(id int64) bool { return id == from }), from)
	}
	skipped = slices.DeleteFunc(skipped, func(id int64) bool {
		return !slices.ContainsFunc(items, func(item api.InboxItem) bool { return item.ID == id })
	})
	items = inbox_service.QueueOrder(items, skipped)
	next := slices.IndexFunc(items, func(item api.InboxItem) bool { return item.ID == to })
	if next < 0 {
		next = slices.IndexFunc(items, func(item api.InboxItem) bool { return item.ID != from })
	}
	if next < 0 {
		ctx.DeleteSiteCookie(inbox_service.QueueCookie)
		ctx.Flash.Success(ctx.Tr("inbox.queue_finished", ctx.Tr("inbox.view_"+view)))
		ctx.Redirect(back)
		return
	}
	ctx.SetSiteCookie(inbox_service.QueueCookie, inbox_service.FormatQueueCookie(view, skipped), 0)
	item := items[next]
	// decision items open on the diff, every other kind on the conversation
	target := item.HTMLURL
	if strings.HasPrefix(item.Action.URL, item.HTMLURL) {
		target = item.Action.URL
	}
	if did := ctx.FormString("did"); from > 0 && did != "" && !ctx.FormBool("skip") {
		if u, err := url.Parse(target); err == nil {
			q := u.Query()
			q.Set("done", strconv.FormatInt(from, 10))
			q.Set("did", did)
			u.RawQuery = q.Encode()
			target = u.String()
		}
	}
	ctx.Redirect(target)
}
