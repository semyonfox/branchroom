// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"html/template"
	"maps"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/unit"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/base"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/log"
	"gitea.dev/modules/translation"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/context"
	pull_service "gitea.dev/services/pull"
)

type statusCheckKind struct{ KindName, countTrKey, strokeClass string }

var (
	statusCheckFailing    = statusCheckKind{"failing", "repo.pulls.status_checks_failing", "tw-stroke-red"}
	statusCheckCancelled  = statusCheckKind{"cancelled", "repo.pulls.status_checks_cancelled", "tw-stroke-red"}
	statusCheckPending    = statusCheckKind{"pending", "repo.pulls.status_checks_pending", "tw-stroke-yellow"}
	statusCheckInProgress = statusCheckKind{"in_progress", "repo.pulls.status_checks_in_progress", "tw-stroke-yellow"}
	statusCheckExpected   = statusCheckKind{"expected", "repo.pulls.status_checks_expected", "tw-stroke-yellow"}
	statusCheckSkipped    = statusCheckKind{"skipped", "repo.pulls.status_checks_skipped", "tw-stroke-grey-light"}
	statusCheckSuccessful = statusCheckKind{"successful", "repo.pulls.status_checks_successful", "tw-stroke-green"}
)

var statusCheckKinds = []statusCheckKind{statusCheckFailing, statusCheckCancelled, statusCheckPending, statusCheckInProgress, statusCheckSkipped, statusCheckExpected, statusCheckSuccessful}

// listGroup is the group a kind's checks are listed in, GitHub lists cancelled checks with the failing ones
func (k statusCheckKind) listGroup() statusCheckKind {
	switch k {
	case statusCheckCancelled:
		return statusCheckFailing
	case statusCheckExpected:
		return statusCheckPending
	default:
		return k
	}
}

type pullStatusCheck struct {
	statusID                                          int64
	StatusContext, StatusDescription, StatusTargetURL string
	StatusState                                       commitstatus.CommitStatusState
	ActionStatus                                      string
	IsRequired                                        bool
}

type statusCheckGroup struct {
	CheckKind    statusCheckKind
	StatusChecks []*pullStatusCheck
}

func (g *statusCheckGroup) GroupTitle(locale translation.Locale) template.HTML {
	return locale.TrN(len(g.StatusChecks), "repo.pulls.status_checks_count_1", "repo.pulls.status_checks_count_n", locale.Tr(g.CheckKind.countTrKey, len(g.StatusChecks)))
}

func (d *pullCommitStatusCheckData) groupStatuses(commitStatuses []*git_model.CommitStatus, requiredContexts []string, actionsStatuses actions_module.CommitActionsStatusMap, locale translation.Locale) {
	d.counts = map[statusCheckKind]int{}
	byKind := map[statusCheckKind][]*pullStatusCheck{}
	add := func(kind statusCheckKind, check *pullStatusCheck) {
		d.counts[kind]++
		byKind[kind.listGroup()] = append(byKind[kind.listGroup()], check)
	}
	checks := make([]*pullStatusCheck, len(commitStatuses))
	for i, cs := range commitStatuses {
		checks[i] = &pullStatusCheck{
			statusID:      cs.ID,
			StatusContext: cs.Context, StatusDescription: cs.Description, StatusTargetURL: cs.TargetURL,
			StatusState: cs.State, ActionStatus: actionsStatuses.IconStatus(cs),
		}
		actionStatus := actionsStatuses[cs.ID]
		kind := statusCheckPending // unknown states count as pending, like in the combined status
		switch {
		case actionStatus.IsCancelled() && cs.State.IsFailure():
			kind = statusCheckCancelled
		case cs.State.IsError() || cs.State.IsFailure() || cs.State.IsWarning():
			kind = statusCheckFailing
		case cs.State == commitstatus.CommitStatusRunning || actionStatus.IsRunning() && cs.State.IsPending():
			kind = statusCheckInProgress
		case cs.State.IsSuccess():
			kind = statusCheckSuccessful
		case cs.State.IsSkipped():
			kind = statusCheckSkipped
		}
		add(kind, checks[i])
	}
	for _, requiredContext := range requiredContexts {
		matchesRequiredContext := pull_service.RequiredContextMatcher(requiredContext)
		contextFound := false
		for _, check := range checks {
			if matchesRequiredContext(check.StatusContext) {
				check.IsRequired = true
				contextFound = true
			}
		}
		if !contextFound {
			add(statusCheckExpected, &pullStatusCheck{
				StatusContext: requiredContext, StatusDescription: locale.TrString("repo.pulls.status_checks_waiting"),
				StatusState: commitstatus.CommitStatusPending, IsRequired: true,
			})
		}
	}
	for _, kind := range statusCheckKinds {
		if checks := byKind[kind]; len(checks) > 0 {
			slices.SortStableFunc(checks, func(first, second *pullStatusCheck) int {
				return base.NaturalSortCompare(first.StatusContext, second.StatusContext)
			})
			d.StatusCheckGroups = append(d.StatusCheckGroups, &statusCheckGroup{CheckKind: kind, StatusChecks: checks})
		}
	}
}

func (d *pullCommitStatusCheckData) count(kinds ...statusCheckKind) (count int) {
	for _, kind := range kinds {
		count += d.counts[kind]
	}
	return count
}

func (d *pullCommitStatusCheckData) allFinishedSuccessfully() bool {
	return d.count(statusCheckSuccessful, statusCheckSkipped) == d.count(statusCheckKinds...)
}

func (d *pullCommitStatusCheckData) AllPassed() bool {
	return d.allFinishedSuccessfully() && d.RequireApprovalRunCount == 0
}

func (d *pullCommitStatusCheckData) StatusChecksSection(locale translation.Locale) *pullMergeBoxSection {
	parts := make([]string, 0, len(statusCheckKinds))
	for _, kind := range statusCheckKinds {
		if count := d.count(kind); count > 0 {
			parts = append(parts, string(locale.Tr(kind.countTrKey, count)))
		}
	}
	total := d.count(statusCheckKinds...)
	section := &pullMergeBoxSection{
		StatusIcon: "octicon-check", StatusIconClass: "tw-bg-green", SectionTitle: locale.Tr("repo.pulls.status_checks_success"),
		SectionDetails: []template.HTML{locale.TrN(total, "repo.pulls.status_checks_count_1", "repo.pulls.status_checks_count_n", template.HTML(strings.Join(parts, ", ")))},
	}
	allFailed := d.RequireApprovalRunCount == 0 && d.count(statusCheckFailing) == total
	switch {
	case d.RequireApprovalRunCount > 0:
		section.StatusIcon, section.StatusIconClass = "octicon-alert-fill", "tw-bg-grey-light"
		section.SectionTitle = locale.TrN(d.RequireApprovalRunCount, "repo.pulls.status_checks_need_approvals", "repo.pulls.status_checks_need_approvals_n", d.RequireApprovalRunCount)
		section.SectionDetails = []template.HTML{locale.Tr("repo.pulls.status_checks_need_approvals_helper")}
	case allFailed:
		section.StatusIcon, section.StatusIconClass, section.SectionTitle = "octicon-x", "tw-bg-red", locale.Tr("repo.pulls.status_checks_all_failed")
	case d.count(statusCheckFailing) > 0:
		section.SectionTitle = locale.Tr("repo.pulls.status_checks_failure")
	case !d.allFinishedSuccessfully():
		section.SectionTitle = locale.Tr("repo.pulls.status_checking")
	}
	if !d.allFinishedSuccessfully() && !allFailed {
		section.ProgressSegments = d.progressSegments()
	}
	return section
}

type statusCheckProgressSegment struct {
	StrokeClass            string
	DashLength, DashOffset float64
}

func (d *pullCommitStatusCheckData) progressSegments() (segments []statusCheckProgressSegment) {
	const segmentGap = 5
	total, start := float64(d.count(statusCheckKinds...)), segmentGap/2.0
	for _, kinds := range [][]statusCheckKind{{statusCheckSuccessful}, {statusCheckSkipped}, {statusCheckPending, statusCheckInProgress, statusCheckExpected}, {statusCheckFailing, statusCheckCancelled}} {
		count := d.count(kinds...)
		if count == 0 {
			continue
		}
		length := 100 * float64(count) / total
		segments = append(segments, statusCheckProgressSegment{StrokeClass: kinds[0].strokeClass, DashLength: max(length-segmentGap, 0), DashOffset: -start})
		start += length
	}
	if len(segments) == 1 {
		segments[0].DashLength, segments[0].DashOffset = 100, 0
	}
	return segments
}

// explainWaitingChecks replaces the description of Actions jobs no runner will pick up with the reason
func (d *pullCommitStatusCheckData) explainWaitingChecks(ctx *context.Context, commitStatuses []*git_model.CommitStatus, actionsStatuses actions_module.CommitActionsStatusMap) {
	jobIDs := map[int64]int64{} // commit status ID to job ID
	for _, cs := range commitStatuses {
		if actionsStatuses[cs.ID].IsWaiting() {
			if _, jobID, ok := cs.ParseGiteaActionsTargetURL(ctx); ok {
				jobIDs[cs.ID] = jobID
			}
		}
	}
	if len(jobIDs) == 0 {
		return
	}
	jobs := map[int64]*actions_model.ActionRunJob{}
	if err := db.GetEngine(ctx).In("id", slices.Collect(maps.Values(jobIDs))).And("repo_id = ?", ctx.Repo.Repository.ID).Find(&jobs); err != nil {
		log.Error("find waiting jobs: %v", err)
		return
	}
	runners, err := actions_service.FindRunnersForRepo(ctx, ctx.Repo.Repository.ID, ctx.Repo.Repository.OwnerID)
	if err != nil {
		log.Error("FindRunnersForRepo: %v", err)
		return
	}
	for _, group := range d.StatusCheckGroups {
		for _, check := range group.StatusChecks {
			job := jobs[jobIDs[check.statusID]]
			if job == nil || job.IsReusableCaller {
				continue
			}
			if detail := runners.Describe(ctx.Locale, job.RunsOnGroup, job.RunsOn, job.RunsOnDisplay(), ctx.Repo.Permission.CanWrite(unit.TypeActions)); detail != "" {
				check.StatusDescription = detail
			}
		}
	}
}
