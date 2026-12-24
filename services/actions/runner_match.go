// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/container"
	"gitea.dev/modules/translation"
)

type RunnerMatch int

// ordered by how close a runner is to taking the job, the closest runner decides what is missing
const (
	RunnerMatchNoneAvailable RunnerMatch = iota // no enabled runner is registered for the repository
	RunnerMatchNotRequired                      // no runner is in the only group the repository may use
	RunnerMatchWrongGroup                       // no runner is in the group the job asks for
	RunnerMatchNoLabel                          // no runner of that group has the job's labels
	RunnerMatchDisabled                         // the runners that can run the job are disabled
	RunnerMatchOffline                          // the runners that can run the job are offline
	RunnerMatchBusy                             // an online runner can run the job once it is free
)

// RunnersForRepo are the runners a repository's jobs can be assigned to
type RunnersForRepo struct {
	runners         []*actions_model.ActionRunner
	ownerGroupNames container.Set[string]
	requiredGroupID int64
	requiredGroup   *actions_model.ActionRunnerGroup // nil if it was deleted with its owner
}

func FindRunnersForRepo(ctx context.Context, repoID, ownerID int64) (*RunnersForRepo, error) {
	r := &RunnersForRepo{}
	var err error
	if r.runners, err = db.Find[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{RepoID: repoID, WithAvailable: true}); err != nil {
		return nil, err
	}
	if err := actions_model.RunnerList(r.runners).LoadGroups(ctx); err != nil {
		return nil, err
	}
	if r.ownerGroupNames, err = actions_model.FindRunnerGroupNames(ctx, ownerID); err != nil {
		return nil, err
	}
	if r.requiredGroupID, err = actions_model.RequiredRunnerGroupID(ctx, repoID); err != nil {
		return nil, err
	}
	if r.requiredGroupID != 0 {
		if r.requiredGroup, _, err = db.GetByID[actions_model.ActionRunnerGroup](ctx, r.requiredGroupID); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Match tells whether a job with runs-on group and labels can be picked up, with the same rules runners pick jobs by
func (r *RunnersForRepo) Match(runsOnGroup string, runsOn []string) RunnerMatch {
	match, _ := r.closest(runsOnGroup, runsOn)
	return match
}

func (r *RunnersForRepo) closest(runsOnGroup string, runsOn []string) (match RunnerMatch, runners []*actions_model.ActionRunner) {
	for _, runner := range r.runners {
		m := r.matchRunner(runner, runsOnGroup, runsOn)
		if m > match {
			match, runners = m, nil
		}
		if m == match {
			runners = append(runners, runner)
		}
	}
	return match, runners
}

func (r *RunnersForRepo) matchRunner(runner *actions_model.ActionRunner, runsOnGroup string, runsOn []string) RunnerMatch {
	match := RunnerMatchBusy
	switch {
	case r.requiredGroupID != 0 && runner.GroupID != r.requiredGroupID:
		match = RunnerMatchNotRequired
	case runsOnGroup != "" && !runner.CanRunJob(runsOnGroup, nil, r.ownerGroupNames):
		match = RunnerMatchWrongGroup
	case !runner.CanRunJob(runsOnGroup, runsOn, r.ownerGroupNames):
		match = RunnerMatchNoLabel
	case runner.IsDisabled:
		return RunnerMatchDisabled
	case !runner.IsOnline():
		return RunnerMatchOffline
	}
	if runner.IsDisabled {
		return RunnerMatchNoneAvailable // enabling it wouldn't help
	}
	return match
}

func runnerLabels(runners []*actions_model.ActionRunner) []string {
	var labels []string
	for _, runner := range runners {
		for _, label := range runner.AgentLabels {
			if !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
	}
	return labels
}

const maxNamedRunners = 3

// Describe explains why a waiting job has not started and what to do about it, it is empty when a busy runner will pick it up.
// Only name the runners and the required group to people who can write to Actions, they may belong to the organisation or the site
func (r *RunnersForRepo) Describe(locale translation.Locale, runsOnGroup string, runsOn, runsOnDisplay []string, nameRunners bool) string {
	labels := strings.Join(runsOnDisplay, ", ")
	match, runners := r.closest(runsOnGroup, runsOn)
	var reason string
	switch match {
	case RunnerMatchBusy:
		return ""
	case RunnerMatchWrongGroup:
		reason = locale.TrString("actions.runs.waiting.wrong_group", runsOnGroup)
	case RunnerMatchDisabled:
		reason = locale.TrString("actions.runs.waiting.disabled", labels)
	case RunnerMatchOffline:
		reason = locale.TrString("actions.runs.waiting.offline", labels)
	case RunnerMatchNoLabel:
		if offered := runnerLabels(runners); len(offered) > 0 {
			reason = locale.TrString("actions.runs.waiting.no_label", labels, strings.Join(offered, ", "))
		} else {
			reason = locale.TrString("actions.runs.waiting.no_label_none", labels)
		}
	default:
		if r.requiredGroupID == 0 {
			return locale.TrString("actions.runs.waiting.none_available")
		}
	}
	if nameRunners && (match == RunnerMatchDisabled || match == RunnerMatchOffline) {
		names := make([]string, 0, maxNamedRunners)
		for _, runner := range runners[:min(len(runners), maxNamedRunners)] {
			names = append(names, runner.Name)
		}
		reason += " " + locale.TrString("actions.runs.waiting.runners", strings.Join(names, ", "))
	}
	return strings.TrimSpace(r.describeRequirement(locale, match, nameRunners) + " " + reason)
}

func (r *RunnersForRepo) describeRequirement(locale translation.Locale, match RunnerMatch, nameGroup bool) string {
	noRunner := match == RunnerMatchNotRequired || match == RunnerMatchNoneAvailable
	switch {
	case r.requiredGroupID == 0:
		return ""
	case r.requiredGroup == nil:
		return locale.TrString("actions.runs.waiting.required_group_gone")
	case !nameGroup && noRunner:
		return locale.TrString("actions.runs.waiting.required_group_hidden_none")
	case !nameGroup:
		return locale.TrString("actions.runs.waiting.required_group_hidden")
	case noRunner:
		return locale.TrString("actions.runs.waiting.required_group_none", r.requiredGroup.Name)
	}
	return locale.TrString("actions.runs.waiting.required_group", r.requiredGroup.Name)
}
