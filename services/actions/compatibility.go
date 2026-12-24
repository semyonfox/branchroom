// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"regexp"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unit"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/actions/jobparser"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"

	"go.yaml.in/yaml/v4"
)

// CompatibilityStatus says whether a workflow runs as it is, runs once changed, or never runs here
type CompatibilityStatus string

// ordered from best to worst
const (
	CompatibilityWillRun      CompatibilityStatus = "will_run"
	CompatibilityNeedsChanges CompatibilityStatus = "needs_changes"
	CompatibilityUnsupported  CompatibilityStatus = "unsupported"
)

func (s CompatibilityStatus) worse(other CompatibilityStatus) bool {
	order := []CompatibilityStatus{CompatibilityWillRun, CompatibilityNeedsChanges, CompatibilityUnsupported}
	return slices.Index(order, s) > slices.Index(order, other)
}

// CompatibilityFinding is one reason a workflow does not run as on GitHub, Code names the locale keys actions.compat.<code> taking Args and actions.compat.<code>_fix taking none
type CompatibilityFinding struct {
	Status CompatibilityStatus
	Job    string
	Code   string
	Args   []any
}

func (f *CompatibilityFinding) Message(locale translation.Locale) string {
	return locale.TrString("actions.compat."+f.Code, f.Args...)
}

func (f *CompatibilityFinding) Fix(locale translation.Locale) string {
	return locale.TrString("actions.compat." + f.Code + "_fix")
}

type WorkflowCompatibility struct {
	Path     string
	Status   CompatibilityStatus
	Findings []*CompatibilityFinding
}

func (w *WorkflowCompatibility) add(status CompatibilityStatus, job, code string, args ...any) {
	w.Findings = append(w.Findings, &CompatibilityFinding{Status: status, Job: job, Code: code, Args: args})
	if status.worse(w.Status) {
		w.Status = status
	}
}

// githubOnlyActions call GitHub APIs Cearta does not have
var githubOnlyActions = map[string]string{
	"github/codeql-action/init":        "CodeQL",
	"github/codeql-action/analyze":     "CodeQL",
	"actions/deploy-pages":             "Pages",
	"actions/configure-pages":          "Pages",
	"actions/dependency-review-action": "dependency graph",
}

var secretRefRegexp = regexp.MustCompile(`secrets\.([A-Za-z_][A-Za-z0-9_]*)`)

type compatibilityChecker struct {
	repo    *repo_model.Repository
	runners *RunnersForRepo
	secrets container.Set[string]
	config  *repo_model.ActionsConfig

	environments container.Set[string]
}

// CheckWorkflowCompatibility lists what the workflows of the commit need to run here, every folder of WORKFLOW_DIRS included
func CheckWorkflowCompatibility(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, commit *git.Commit) (readDir string, _ []*WorkflowCompatibility, _ error) {
	checker := &compatibilityChecker{repo: repo}
	var err error
	if checker.runners, err = FindRunnersForRepo(ctx, repo.ID, repo.OwnerID); err != nil {
		return "", nil, err
	}
	if err := checker.loadSecretsAndEnvironments(ctx); err != nil {
		return "", nil, err
	}
	if actionsUnit, err := repo.GetUnit(ctx, unit.TypeActions); err == nil {
		checker.config = actionsUnit.ActionsConfig()
	}

	var result []*WorkflowCompatibility
	for _, dir := range setting.Actions.WorkflowDirs {
		entries, err := actions_module.ListWorkflowsInDir(ctx, gitRepo, commit, dir)
		if err != nil {
			return "", nil, err
		}
		if len(entries) == 0 {
			continue
		}
		ignoredBy := readDir
		if readDir == "" {
			readDir = dir
		}
		for _, entry := range entries {
			workflow := &WorkflowCompatibility{Path: dir + "/" + entry.Name(), Status: CompatibilityWillRun}
			result = append(result, workflow)
			if ignoredBy != "" {
				workflow.add(CompatibilityUnsupported, "", "ignored", ignoredBy)
				continue
			}
			content, err := actions_module.GetContentFromEntry(ctx, gitRepo, entry)
			if err != nil {
				return "", nil, err
			}
			checker.check(ctx, workflow, entry.Name(), content)
		}
	}
	return readDir, result, nil
}

func (c *compatibilityChecker) loadSecretsAndEnvironments(ctx context.Context) error {
	c.environments = make(container.Set[string])
	c.secrets = container.SetOf("GITHUB_TOKEN", "GITEA_TOKEN")
	for _, scope := range []actions_model.BelongingScope{actions_model.BelongingScopeOwner(c.repo.OwnerID), actions_model.BelongingScopeRepo(c.repo.ID)} {
		secrets, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: scope})
		if err != nil {
			return err
		}
		for _, secret := range secrets {
			c.secrets.Add(secret.Name)
		}
	}
	envs, err := actions_model.FindEnvironments(ctx, c.repo.ID)
	if err != nil {
		return err
	}
	for _, env := range envs {
		c.environments.Add(env.Name)
		values, err := actions_model.EnvironmentValueNames(ctx, env)
		if err != nil {
			return err
		}
		for _, value := range values {
			c.secrets.Add(value.Name)
		}
	}
	return nil
}

func (c *compatibilityChecker) check(ctx context.Context, w *WorkflowCompatibility, entryName string, content []byte) {
	events, err := actions_module.GetEventsFromContent(content)
	if err != nil {
		w.add(CompatibilityUnsupported, "", "invalid", err.Error())
		return
	}
	workflow, err := jobparser.ReadWorkflow(content)
	if err != nil {
		w.add(CompatibilityUnsupported, "", "invalid", err.Error())
		return
	}
	var environmentJobs struct {
		Jobs map[string]*jobparser.Job `yaml:"jobs"` // the workflow model above drops the environment
	}
	if err := yaml.Unmarshal(content, &environmentJobs); err != nil {
		w.add(CompatibilityUnsupported, "", "invalid", err.Error())
		return
	}
	if c.config != nil && c.config.IsWorkflowDisabled(entryName) {
		w.add(CompatibilityNeedsChanges, "", "disabled")
	}

	firing := 0
	for _, event := range events {
		if !actions_module.CanTrigger(event.Name) {
			w.add(CompatibilityNeedsChanges, "", "trigger", event.Name)
			continue
		}
		firing++
		unsupported := actions_module.UnsupportedActivityTypes[event.Name]
		if types := slices.DeleteFunc(slices.Clone(event.Acts()["types"]), func(t string) bool { return !slices.Contains(unsupported, t) }); len(types) > 0 {
			w.add(CompatibilityNeedsChanges, "", "types", event.Name, strings.Join(types, ", "))
		}
	}
	if firing == 0 && len(events) > 0 {
		w.add(CompatibilityUnsupported, "", "no_trigger")
	}

	for _, secret := range secretRefRegexp.FindAllStringSubmatch(string(content), -1) {
		if !c.secrets.Contains(secret[1]) && !slices.ContainsFunc(w.Findings, func(f *CompatibilityFinding) bool { return f.Code == "secret" && f.Args[0] == secret[1] }) {
			w.add(CompatibilityNeedsChanges, "", "secret", secret[1])
		}
	}

	jobIDs := make([]string, 0, len(workflow.Jobs))
	for id := range workflow.Jobs {
		jobIDs = append(jobIDs, id)
	}
	slices.Sort(jobIDs)
	reportedNoRunner := false
	for _, id := range jobIDs {
		job := workflow.Jobs[id]
		if job.Uses != "" {
			c.checkCalledWorkflow(ctx, w, id, job.Uses)
			continue
		}
		labels, group := job.RunsOnLabels(), job.RunsOnGroup()
		if !slices.ContainsFunc(labels, func(label string) bool { return strings.Contains(label, "${{") }) {
			display := strings.Join(slices.DeleteFunc(slices.Concat(labels, []string{group}), func(s string) bool { return s == "" }), ", ")
			switch c.runners.Match(group, labels) {
			case RunnerMatchNoneAvailable:
				if !reportedNoRunner {
					w.add(CompatibilityNeedsChanges, "", "no_runner")
					reportedNoRunner = true
				}
			case RunnerMatchOffline:
				w.add(CompatibilityNeedsChanges, id, "runner_offline", display)
			case RunnerMatchDisabled:
				w.add(CompatibilityNeedsChanges, id, "runner_disabled", display)
			case RunnerMatchNoLabel:
				w.add(CompatibilityNeedsChanges, id, "runner_label", display)
			case RunnerMatchWrongGroup:
				w.add(CompatibilityNeedsChanges, id, "runner_group", group)
			case RunnerMatchNotRequired:
				if !reportedNoRunner {
					w.add(CompatibilityNeedsChanges, "", "runner_required_group")
					reportedNoRunner = true
				}
			}
		} else {
			w.add(CompatibilityNeedsChanges, id, "runner_dynamic")
		}
		if envJob := environmentJobs.Jobs[id]; envJob == nil {
			continue
		} else if name := envJob.EnvironmentName(); name != "" && !strings.Contains(name, "${{") && !c.environments.Contains(strings.ToLower(name)) {
			w.add(CompatibilityNeedsChanges, id, "environment_missing", name)
		}
		for _, step := range job.Steps {
			c.checkStep(w, id, step.Uses, step.With)
		}
	}
}

func (c *compatibilityChecker) checkCalledWorkflow(ctx context.Context, w *WorkflowCompatibility, jobID, uses string) {
	ref, err := ResolveUses(ctx, uses)
	if err != nil {
		w.add(CompatibilityNeedsChanges, jobID, "called_workflow_invalid", uses)
		return
	}
	if ref.IsLocal() {
		return
	}
	if _, err := repo_model.GetRepositoryByOwnerAndName(ctx, ref.Owner, ref.Repo); err != nil {
		w.add(CompatibilityNeedsChanges, jobID, "called_workflow_missing", uses, ref.Owner+"/"+ref.Repo)
	}
}

func (c *compatibilityChecker) checkStep(w *WorkflowCompatibility, jobID, uses string, with map[string]string) {
	action, _, _ := strings.Cut(uses, "@")
	for prefix, api := range githubOnlyActions {
		if action == prefix || strings.HasPrefix(action, prefix+"/") {
			w.add(CompatibilityNeedsChanges, jobID, "github_only_action", uses, api)
			return
		}
	}
	switch action {
	case "actions/github-script":
		w.add(CompatibilityNeedsChanges, jobID, "github_script", uses)
	case "docker/login-action":
		if strings.Contains(with["registry"], "ghcr.io") && (strings.Contains(with["password"], "GITHUB_TOKEN") || strings.Contains(with["password"], "github.token")) {
			w.add(CompatibilityNeedsChanges, jobID, "ghcr_token")
		}
	}
}
