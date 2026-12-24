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

const (
	RunnerMatchBusy          RunnerMatch = iota // an online runner can run the job once it is free
	RunnerMatchNoneAvailable                    // no enabled runner is registered for the repository
	RunnerMatchOffline                          // the runners that can run the job are offline
	RunnerMatchNoLabel                          // no registered runner has the job's labels
)

// RunnersForRepo are the enabled runners a repository's jobs can be assigned to
type RunnersForRepo struct {
	runners         []*actions_model.ActionRunner
	ownerGroupNames container.Set[string]
}

func FindRunnersForRepo(ctx context.Context, repoID, ownerID int64) (*RunnersForRepo, error) {
	runners, err := db.Find[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{RepoID: repoID, WithAvailable: true})
	if err != nil {
		return nil, err
	}
	runners = slices.DeleteFunc(runners, func(r *actions_model.ActionRunner) bool { return r.IsDisabled })
	if err := actions_model.RunnerList(runners).LoadGroups(ctx); err != nil {
		return nil, err
	}
	ownerGroupNames, err := actions_model.FindRunnerGroupNames(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	return &RunnersForRepo{runners: runners, ownerGroupNames: ownerGroupNames}, nil
}

// Match tells whether a job with runs-on group and labels can be picked up, with the same rules runners pick jobs by
func (r *RunnersForRepo) Match(runsOnGroup string, runsOn []string) RunnerMatch {
	if len(r.runners) == 0 {
		return RunnerMatchNoneAvailable
	}
	match := RunnerMatchNoLabel
	for _, runner := range r.runners {
		if !runner.CanRunJob(runsOnGroup, runsOn, r.ownerGroupNames) {
			continue
		}
		if runner.IsOnline() {
			return RunnerMatchBusy
		}
		match = RunnerMatchOffline
	}
	return match
}

// Labels are the distinct labels of the runners
func (r *RunnersForRepo) Labels() []string {
	var labels []string
	for _, runner := range r.runners {
		for _, label := range runner.AgentLabels {
			if !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
	}
	return labels
}

// Describe explains why a waiting job has not started and what to do about it, it is empty when a busy runner will pick it up
func (r *RunnersForRepo) Describe(locale translation.Locale, runsOnGroup string, runsOn, runsOnDisplay []string) string {
	labels := strings.Join(runsOnDisplay, ", ")
	switch r.Match(runsOnGroup, runsOn) {
	case RunnerMatchNoneAvailable:
		return locale.TrString("actions.runs.waiting.none_available")
	case RunnerMatchOffline:
		return locale.TrString("actions.runs.waiting.offline", labels)
	case RunnerMatchNoLabel:
		if offered := r.Labels(); len(offered) > 0 {
			return locale.TrString("actions.runs.waiting.no_label", labels, strings.Join(offered, ", "))
		}
		return locale.TrString("actions.runs.waiting.no_label_none", labels)
	}
	return ""
}
