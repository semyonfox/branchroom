// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package migration

// RepoSettings is what a source says about how a repository is run, as opposed to what is in it
type RepoSettings struct {
	BranchProtections []*BranchProtection
	Collaborators     []*Collaborator
	Teams             []*Team
	Webhooks          []*Webhook
	Variables         []*ActionsVariable
	Secrets           []*ActionsSecret // only from sources that give the values back
	Notes             []SettingsNote   // what the source could not hand over
}

type BranchProtection struct {
	Pattern                 string
	BlockPush               bool
	AllowForcePush          bool
	AllowDeletion           bool
	RequiredApprovals       int64
	BlockOnRejectedReviews  bool
	BlockOnReviewRequests   bool
	DismissStaleApprovals   bool
	IgnoreStaleApprovals    bool
	RequireCodeOwnerReviews bool
	EnableStatusCheck       bool
	StatusCheckContexts     []string
	RequireUpToDateBranch   bool
	RequireSignedCommits    bool
	EnforceForAdmins        bool
	ProtectedFilePatterns   string
	UnprotectedFilePatterns string
	Unsupported             []string // source settings with no counterpart, in the source's own words
}

type Collaborator struct {
	ExternalID string // the account's id at the source, as a sign-in with that source reports it
	Login      string
	Permission string // admin, write or read
}

type Team struct {
	Name       string
	Slug       string
	Permission string // admin, write or read
}

// Webhook is a repository webhook, without its secret because no source gives that back
type Webhook struct {
	URL               string
	ContentType       string // json or form
	Events            []string
	BranchFilter      string
	SendEverything    bool
	UnsupportedEvents []string
}

type ActionsVariable struct {
	Name  string
	Value string
}

// ActionsSecret is a secret whose value the source was willing to return
type ActionsSecret struct {
	Name  string
	Value string
}

type SettingsNoteKind string

const (
	SettingsNoteSecret           SettingsNoteKind = "secret"
	SettingsNoteOrgSecret        SettingsNoteKind = "org_secret"
	SettingsNoteOrgVariable      SettingsNoteKind = "org_variable"
	SettingsNoteVariable         SettingsNoteKind = "variable"
	SettingsNoteEnvironment      SettingsNoteKind = "environment"
	SettingsNoteWebhook          SettingsNoteKind = "webhook"
	SettingsNoteWebhookSkipped   SettingsNoteKind = "webhook_skipped"
	SettingsNoteWebhookKind      SettingsNoteKind = "webhook_kind"
	SettingsNoteWebhookFormat    SettingsNoteKind = "webhook_format"
	SettingsNoteCollaborator     SettingsNoteKind = "collaborator"
	SettingsNoteCollaboratorRole SettingsNoteKind = "collaborator_role"
	SettingsNoteTeam             SettingsNoteKind = "team"
	SettingsNoteTeamAccess       SettingsNoteKind = "team_access"
	SettingsNoteBranchProtection SettingsNoteKind = "branch_protection"
	SettingsNoteRuleset          SettingsNoteKind = "ruleset"
	SettingsNoteWorkflowToken    SettingsNoteKind = "workflow_token"    // a workflow that uses the token GitHub gives each run
	SettingsNoteWorkflowPlatform SettingsNoteKind = "workflow_platform" // a workflow for another system or processor than most runners have
	SettingsNoteLargeFile        SettingsNoteKind = "large_file"        // an LFS file that a proxy may refuse
	SettingsNoteUnreadable       SettingsNoteKind = "unreadable"
	SettingsNotePageLimit        SettingsNoteKind = "page_limit"
	SettingsNoteNotAdmin         SettingsNoteKind = "not_admin"
	SettingsNoteUnsupported      SettingsNoteKind = "unsupported"
)

var SettingsNoteKinds = []SettingsNoteKind{
	SettingsNoteUnsupported,
	SettingsNoteNotAdmin,
	SettingsNoteUnreadable,
	SettingsNotePageLimit,
	SettingsNoteSecret,
	SettingsNoteOrgSecret,
	SettingsNoteOrgVariable,
	SettingsNoteVariable,
	SettingsNoteEnvironment,
	SettingsNoteWebhook,
	SettingsNoteWebhookSkipped,
	SettingsNoteWebhookKind,
	SettingsNoteWebhookFormat,
	SettingsNoteCollaborator,
	SettingsNoteCollaboratorRole,
	SettingsNoteTeam,
	SettingsNoteTeamAccess,
	SettingsNoteBranchProtection,
	SettingsNoteRuleset,
	SettingsNoteWorkflowToken,
	SettingsNoteWorkflowPlatform,
	SettingsNoteLargeFile,
}

type SettingsNote struct {
	Kind   SettingsNoteKind
	Name   string `json:",omitempty"`
	Detail string `json:",omitempty"`
}

type SettingsReport struct {
	BranchProtections int
	Collaborators     int
	Teams             int
	Webhooks          int
	Variables         int
	Secrets           int
	Notes             []SettingsNote
	Counts            []SettingsCount `json:",omitempty"`
}

type CountKind string

const (
	CountIssues   CountKind = "issues"
	CountPulls    CountKind = "pulls"
	CountComments CountKind = "comments"
	CountReviews  CountKind = "reviews"
	CountReleases CountKind = "releases"
)

var CountKinds = []CountKind{CountIssues, CountPulls, CountComments, CountReviews, CountReleases}

// SettingsCount compares how many the source has with how many arrived
type SettingsCount struct {
	Kind   CountKind
	Source int64
	Here   int64
}

func (c SettingsCount) Missing() bool { return c.Here < c.Source }
