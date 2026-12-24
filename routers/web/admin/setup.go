// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"html/template"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/context"
)

const tplSetup templates.TplName = "admin/setup"

type setupStep struct {
	Key     string // the title is admin.setup.<Key>
	Done    bool
	Skipped bool
	Notes   []template.HTML
	Config  string // app.ini lines to add
	Link    string
	Action  template.HTML
}

func (s *setupStep) Open() bool { return !s.Done && !s.Skipped }

// setupState only holds what cannot be read from the site itself
type setupState struct {
	Skipped []string
}

func (s *setupState) StateName() string { return "cearta-setup" }

type setupCheck struct {
	key  string
	fill func(ctx *context.Context, step *setupStep) error
}

var setupChecks = []setupCheck{
	{"owner", setupOwner},
	{"address", setupAddress},
	{"repository", setupRepository},
	{"runner", setupRunner},
}

func loadSetupSteps(ctx *context.Context) ([]*setupStep, error) {
	state := new(setupState)
	if err := system.AppState.Get(ctx, state); err != nil {
		return nil, err
	}
	steps := make([]*setupStep, 0, len(setupChecks))
	for _, s := range setupChecks {
		step := &setupStep{Key: s.key, Skipped: slices.Contains(state.Skipped, s.key)}
		if err := s.fill(ctx, step); err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}
	return steps, nil
}

// Setup walks a new administrator from an empty site to a passing build
func Setup(ctx *context.Context) {
	steps, err := loadSetupSteps(ctx)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Title"] = ctx.Tr("admin.setup")
	ctx.Data["PageIsAdminSetup"] = true
	ctx.Data["SetupSteps"] = steps
	ctx.Data["SetupFinished"] = !slices.ContainsFunc(steps, (*setupStep).Open)
	ctx.HTML(http.StatusOK, tplSetup)
}

// prepareSetupBanner tells the dashboard whether a setup step is still open
func prepareSetupBanner(ctx *context.Context) {
	steps, err := loadSetupSteps(ctx)
	if err != nil {
		log.Error("loadSetupSteps: %v", err)
		return
	}
	ctx.Data["SetupOpen"] = slices.ContainsFunc(steps, (*setupStep).Open)
}

// SetupSkip skips a step, or opens a skipped one again
func SetupSkip(ctx *context.Context) {
	key := ctx.FormString("step")
	if !slices.ContainsFunc(setupChecks, func(c setupCheck) bool { return c.key == key }) {
		ctx.NotFound()
		return
	}
	state := new(setupState)
	if err := system.AppState.Get(ctx, state); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	state.Skipped = slices.DeleteFunc(state.Skipped, func(s string) bool { return s == key })
	if !ctx.FormBool("undo") {
		state.Skipped = append(state.Skipped, key)
	}
	if err := system.AppState.Set(ctx, state); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Redirect(setting.AppSubURL + "/-/admin/setup")
}

func setupOwner(ctx *context.Context, step *setupStep) error {
	has, err := auth.HasTwoFactorOrWebAuthn(ctx, ctx.Doer.ID)
	if err != nil {
		return err
	}
	if step.Done = has; has {
		return nil
	}
	step.Notes = []template.HTML{ctx.Tr("admin.setup.owner.desc", ctx.Doer.Name)}
	step.Link, step.Action = setting.AppSubURL+"/user/settings/security", ctx.Tr("admin.setup.owner.action")
	return nil
}

func setupAddress(ctx *context.Context, step *setupStep) error {
	current := httplib.GuessCurrentAppURL(ctx)
	var lines []string
	switch {
	case current != setting.AppURL:
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.address.mismatch", current, setting.AppURL))
		lines = append(lines, "[server]", "ROOT_URL = "+current)
	case isLoopbackURL(setting.AppURL):
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.address.local", setting.AppURL))
		lines = append(lines, "[server]", "ROOT_URL = https://git.example.com/")
	default:
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.address.ok", setting.AppURL))
	}
	if setting.MailService == nil {
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.address.no_mail"))
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "[mailer]", "ENABLED = true", "FROM = git@example.com", "PROTOCOL = smtps", "SMTP_ADDR = smtp.example.com", "SMTP_PORT = 465", "USER = ", "PASSWD = ")
	} else {
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.address.mail"))
		step.Link, step.Action = setting.AppSubURL+"/-/admin/config", ctx.Tr("admin.setup.address.action")
	}
	step.Done = len(lines) == 0
	step.Config = strings.Join(lines, "\n")
	return nil
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
}

func setupRepository(ctx *context.Context, step *setupStep) error {
	count, err := repo_model.CountRepositories(ctx, repo_model.CountRepositoryOptions{})
	if err != nil {
		return err
	}
	if step.Done = count > 0; step.Done {
		return nil
	}
	step.Notes = []template.HTML{ctx.Tr("admin.setup.repository.desc")}
	step.Link, step.Action = setting.AppSubURL+"/repo/create", ctx.Tr("admin.setup.repository.action")
	return nil
}

// setupRunner is done after the first passing build, a registered runner alone proves little
func setupRunner(ctx *context.Context, step *setupStep) error {
	if !setting.Actions.Enabled {
		step.Notes = []template.HTML{ctx.Tr("admin.setup.runner.actions_off")}
		step.Config = "[actions]\nENABLED = true"
		return nil
	}
	passed, err := db.Exist[actions_model.ActionRun](ctx, actions_model.FindRunOptions{Status: []actions_model.Status{actions_model.StatusSuccess}}.ToConds())
	if err != nil {
		return err
	}
	if passed {
		step.Done = true
		return nil
	}
	step.Notes = []template.HTML{ctx.Tr("admin.setup.runner.desc")}

	runners, err := db.Find[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{IsDisabled: optional.Some(false)})
	if err != nil {
		return err
	}
	if len(runners) == 0 {
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.runner.none"))
		step.Link, step.Action = setting.AppSubURL+"/-/admin/actions/runners/new", ctx.Tr("admin.setup.runner.add")
		return nil
	}
	online := slices.DeleteFunc(slices.Clone(runners), func(r *actions_model.ActionRunner) bool { return !r.IsOnline() })
	if len(online) == 0 {
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.runner.offline", runners[0].Name))
		step.Link, step.Action = setting.AppSubURL+"/-/admin/actions/runners", ctx.Tr("admin.setup.runner.look")
		return nil
	}
	step.Notes = append(step.Notes, ctx.Tr("admin.setup.runner.online", online[0].Name))
	return setupFirstBuild(ctx, step, online[0])
}

func setupFirstBuild(ctx *context.Context, step *setupStep, runner *actions_model.ActionRunner) error {
	run := new(actions_model.ActionRun)
	has, err := db.GetEngine(ctx).Desc("id").Get(run)
	if err != nil {
		return err
	}
	if has {
		if err := run.LoadAttributes(ctx); err != nil {
			return err
		}
		return setupLastRun(ctx, step, run)
	}

	repo := new(repo_model.Repository)
	has, err = db.GetEngine(ctx).Where("is_archived = ? AND is_mirror = ? AND is_empty = ?", false, false, false).Desc("id").Get(repo)
	if err != nil {
		return err
	}
	if !has {
		step.Notes = append(step.Notes, ctx.Tr("admin.setup.runner.no_repository"))
		return nil
	}
	step.Link = repo.Link() + "/_new/" + util.PathEscapeSegments(repo.DefaultBranch) + "/?" + url.Values{
		"filename": {setting.Actions.WorkflowDirs[0] + "/hello.yml"},
		"value":    {firstWorkflow(runner.AgentLabels)},
	}.Encode()
	step.Action = ctx.Tr("admin.setup.runner.workflow", repo.FullName())
	return nil
}

func setupLastRun(ctx *context.Context, step *setupStep, run *actions_model.ActionRun) error {
	step.Link, step.Action = run.Link(), ctx.Tr("admin.setup.runner.open_run")
	if !run.Status.IsWaiting() {
		step.Notes = append(step.Notes, ctx.Tr(util.Iif(run.Status.IsDone(), "admin.setup.runner.failed", "admin.setup.runner.running"), run.Title))
		return nil
	}
	jobs, err := actions_model.GetLatestAttemptJobsByRepoAndRunID(ctx, run.RepoID, run.ID)
	if err != nil {
		return err
	}
	available, err := actions_service.FindRunnersForRepo(ctx, run.RepoID, run.Repo.OwnerID)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if reason := available.Describe(ctx.Locale, job.RunsOnGroup, job.RunsOn, job.RunsOnDisplay(), true); job.Status.IsWaiting() && reason != "" {
			step.Notes = append(step.Notes, ctx.Tr("admin.setup.runner.stuck", run.Title, reason))
			return nil
		}
	}
	step.Notes = append(step.Notes, ctx.Tr("admin.setup.runner.running", run.Title))
	return nil
}

// firstWorkflow uses no other actions, so it also passes on a site without access to github.com
func firstWorkflow(labels []string) string {
	label := "ubuntu-latest"
	if len(labels) > 0 && !slices.Contains(labels, label) {
		label = labels[0]
	}
	return `on: push

jobs:
  hello:
    runs-on: ` + label + `
    steps:
      - run: echo "it works"
`
}
