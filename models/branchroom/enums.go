// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

type ScopeKind string

const (
	ScopeKindRepository  ScopeKind = "repository"
	ScopeKindEnvironment ScopeKind = "environment"
)

func IsScopeKindValid(kind ScopeKind) bool {
	return kind == ScopeKindRepository || kind == ScopeKindEnvironment
}

type ScopeState string

const (
	ScopeStateActive   ScopeState = "active"
	ScopeStateDisabled ScopeState = "disabled"
	ScopeStateRetired  ScopeState = "retired"
)

func IsScopeStateValid(state ScopeState) bool {
	switch state {
	case ScopeStateActive, ScopeStateDisabled, ScopeStateRetired:
		return true
	default:
		return false
	}
}

// ScopeOwnerType identifies the recorded scope owner. It is metadata, not an implicit grant.
type ScopeOwnerType string

const (
	ScopeOwnerTypeUser         ScopeOwnerType = "user"
	ScopeOwnerTypeTeam         ScopeOwnerType = "team"
	ScopeOwnerTypeOrganization ScopeOwnerType = "organization"
)

func IsScopeOwnerTypeValid(ownerType ScopeOwnerType) bool {
	switch ownerType {
	case ScopeOwnerTypeUser, ScopeOwnerTypeTeam, ScopeOwnerTypeOrganization:
		return true
	default:
		return false
	}
}

type SubjectType string

const (
	SubjectTypeUser        SubjectType = "user"
	SubjectTypeTeam        SubjectType = "team"
	SubjectTypeActionsTask SubjectType = "actions_task"
	SubjectTypeDeployKey   SubjectType = "deploy_key"
)

func IsSubjectTypeValid(subjectType SubjectType) bool {
	switch subjectType {
	case SubjectTypeUser, SubjectTypeTeam, SubjectTypeActionsTask, SubjectTypeDeployKey:
		return true
	default:
		return false
	}
}

type Action string

const (
	ActionDiscover     Action = "discover"
	ActionReadSource   Action = "read_source"
	ActionWriteSource  Action = "write_source"
	ActionWriteReview  Action = "write_review"
	ActionMaterialize  Action = "materialize"
	ActionReadHistory  Action = "read_history"
	ActionPublish      Action = "publish"
	ActionManagePolicy Action = "manage_policy"
)

func IsActionValid(action Action) bool {
	switch action {
	case ActionDiscover, ActionReadSource, ActionWriteSource, ActionWriteReview, ActionMaterialize, ActionReadHistory, ActionPublish, ActionManagePolicy:
		return true
	default:
		return false
	}
}

type ActorType string

const (
	ActorTypeAnonymous   ActorType = "anonymous"
	ActorTypeUser        ActorType = "user"
	ActorTypeActionsTask ActorType = "actions_task"
	ActorTypeDeployKey   ActorType = "deploy_key"
	ActorTypeSystem      ActorType = "system"
)

func IsActorTypeValid(actorType ActorType) bool {
	switch actorType {
	case ActorTypeAnonymous, ActorTypeUser, ActorTypeActionsTask, ActorTypeDeployKey, ActorTypeSystem:
		return true
	default:
		return false
	}
}

// ResourceType identifies a logical resource and never a storage path.
type ResourceType string

const (
	ResourceTypeScope       ResourceType = "scope"
	ResourceTypeRepository  ResourceType = "repository"
	ResourceTypeEnvironment ResourceType = "environment"
	ResourceTypeWorkspace   ResourceType = "workspace"
)

func IsResourceTypeValid(resourceType ResourceType) bool {
	switch resourceType {
	case ResourceTypeScope, ResourceTypeRepository, ResourceTypeEnvironment, ResourceTypeWorkspace:
		return true
	default:
		return false
	}
}

type Surface string

const (
	SurfaceWeb     Surface = "web"
	SurfaceAPI     Surface = "api"
	SurfaceGitHTTP Surface = "git_http"
	SurfaceGitSSH  Surface = "git_ssh"
	SurfaceActions Surface = "actions"
	SurfaceSystem  Surface = "system"
	// SurfaceBranchroomReceive classifies audit records from the Branchroom pre-receive admission path only.
	SurfaceBranchroomReceive Surface = "branchroom_receive"
)

func IsSurfaceValid(surface Surface) bool {
	switch surface {
	case SurfaceWeb, SurfaceAPI, SurfaceGitHTTP, SurfaceGitSSH, SurfaceActions, SurfaceSystem, SurfaceBranchroomReceive:
		return true
	default:
		return false
	}
}

type DecisionResult string

const (
	DecisionResultAllow DecisionResult = "allow"
	DecisionResultDeny  DecisionResult = "deny"
)

func IsDecisionResultValid(result DecisionResult) bool {
	return result == DecisionResultAllow || result == DecisionResultDeny
}
