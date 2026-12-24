// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/container"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"

	"github.com/stretchr/testify/assert"
)

func TestRunnersForRepoMatch(t *testing.T) {
	gpu := &actions_model.ActionRunnerGroup{ID: 7, Name: "gpu", LowerName: "gpu"}
	online := timeutil.TimeStampNow()
	runner := func(change func(*actions_model.ActionRunner)) *actions_model.ActionRunner {
		r := &actions_model.ActionRunner{Name: "secret-name", AgentLabels: []string{"linux"}, LastOnline: online, LastActive: online}
		change(r)
		return r
	}
	busy := runner(func(*actions_model.ActionRunner) {})
	offline := runner(func(r *actions_model.ActionRunner) { r.LastOnline, r.LastActive = 1, 1 })
	disabled := runner(func(r *actions_model.ActionRunner) { r.IsDisabled = true })
	otherLabel := runner(func(r *actions_model.ActionRunner) { r.AgentLabels = []string{"windows"} })
	disabledOther := runner(func(r *actions_model.ActionRunner) { r.AgentLabels, r.IsDisabled = []string{"windows"}, true })
	grouped := runner(func(r *actions_model.ActionRunner) { r.GroupID, r.Group = gpu.ID, gpu })

	for _, c := range []struct {
		name     string
		runners  []*actions_model.ActionRunner
		group    string
		required int64
		expected RunnerMatch
	}{
		{"none", nil, "", 0, RunnerMatchNoneAvailable},
		{"only a disabled runner that could not run it", []*actions_model.ActionRunner{disabledOther}, "", 0, RunnerMatchNoneAvailable},
		{"wrong label", []*actions_model.ActionRunner{otherLabel, disabledOther}, "", 0, RunnerMatchNoLabel},
		{"disabled is closer than a wrong label", []*actions_model.ActionRunner{otherLabel, disabled}, "", 0, RunnerMatchDisabled},
		{"offline is closer than disabled", []*actions_model.ActionRunner{offline, disabled}, "", 0, RunnerMatchOffline},
		{"busy", []*actions_model.ActionRunner{offline, busy}, "", 0, RunnerMatchBusy},
		{"wrong group", []*actions_model.ActionRunner{busy}, "gpu", 0, RunnerMatchWrongGroup},
		{"right group", []*actions_model.ActionRunner{busy, grouped}, "gpu", 0, RunnerMatchBusy},
		{"outside the required group", []*actions_model.ActionRunner{busy}, "", gpu.ID, RunnerMatchNotRequired},
		{"inside the required group", []*actions_model.ActionRunner{busy, grouped}, "", gpu.ID, RunnerMatchBusy},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &RunnersForRepo{runners: c.runners, requiredGroupID: c.required, requiredGroup: gpu, ownerGroupNames: container.Set[string]{}}
			assert.Equal(t, c.expected, r.Match(c.group, []string{"linux"}))
		})
	}

	r := &RunnersForRepo{runners: []*actions_model.ActionRunner{offline}}
	assert.Contains(t, r.Describe(translation.MockLocale{}, "", []string{"linux"}, []string{"linux"}, true), "secret-name")
	assert.NotContains(t, r.Describe(translation.MockLocale{}, "", []string{"linux"}, []string{"linux"}, false), "secret-name", "readers don't learn the names of shared runners")
}
