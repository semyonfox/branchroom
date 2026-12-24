// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"regexp"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

type AreaKind string

const (
	AreaKindBranch AreaKind = "branch"
	AreaKindFolder AreaKind = "folder"
)

// Area links a repository to the hidden repository that stores its private work.
// Its scope belongs to the hidden repository, so nothing about it shows up on the public one.
type Area struct {
	ID           int64              `xorm:"pk autoincr"`
	ScopeID      int64              `xorm:"UNIQUE NOT NULL"`
	RepoID       int64              `xorm:"INDEX NOT NULL"`
	HiddenRepoID int64              `xorm:"UNIQUE NOT NULL"`
	Name         string             `xorm:"VARCHAR(100) NOT NULL"`
	Kind         AreaKind           `xorm:"VARCHAR(16) NOT NULL"`
	FolderPath   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CreatedByID  int64              `xorm:"NOT NULL"`
	CreatedUnix  timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (Area) TableName() string { return "branchroom_area" }

func init() {
	db.RegisterModel(new(Area))
}

var areaNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

func IsAreaNameValid(name string) bool { return areaNamePattern.MatchString(name) }

// AreaRole is what one person may do in a private area. Each role includes the one before it.
type AreaRole string

const (
	AreaRoleRead    AreaRole = "read"
	AreaRoleWrite   AreaRole = "write"
	AreaRolePublish AreaRole = "publish"
)

func (role AreaRole) CanWrite() bool { return role == AreaRoleWrite || role == AreaRolePublish }

// Actions returns the grants a role consists of, nil for an unknown role.
func (role AreaRole) Actions() []Action {
	switch role {
	case AreaRoleRead:
		return []Action{ActionReadSource}
	case AreaRoleWrite:
		return []Action{ActionReadSource, ActionWriteSource}
	case AreaRolePublish:
		return []Action{ActionReadSource, ActionWriteSource, ActionPublish}
	}
	return nil
}

func areaRoleFromActions(actions []Action) AreaRole {
	switch {
	case !slices.Contains(actions, ActionReadSource):
		return ""
	case slices.Contains(actions, ActionPublish):
		return AreaRolePublish
	case slices.Contains(actions, ActionWriteSource):
		return AreaRoleWrite
	}
	return AreaRoleRead
}

func getArea(ctx context.Context, where string, args ...any) (*Area, error) {
	area := new(Area)
	has, err := db.GetEngine(ctx).Where(where, args...).Get(area)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.NewNotExistErrorf("private area does not exist")
	}
	return area, nil
}

func GetAreaByHiddenRepoID(ctx context.Context, hiddenRepoID int64) (*Area, error) {
	return getArea(ctx, "hidden_repo_id = ?", hiddenRepoID)
}

func GetAreaByRepoIDAndID(ctx context.Context, repoID, id int64) (*Area, error) {
	return getArea(ctx, "repo_id = ? AND id = ?", repoID, id)
}

// FindAreasByRepoID returns every area of a repository, oldest first. Callers must filter before showing any.
func FindAreasByRepoID(ctx context.Context, repoID int64) ([]*Area, error) {
	areas := make([]*Area, 0, 2)
	return areas, db.GetEngine(ctx).Where("repo_id = ?", repoID).Asc("id").Find(&areas)
}

// GetAreaRole returns the role a user's live grants add up to, empty for none.
func GetAreaRole(ctx context.Context, scopeID, userID int64, now timeutil.TimeStamp) (AreaRole, error) {
	var actions []Action
	err := db.GetEngine(ctx).Table("branchroom_grant").Cols("action").
		Where("scope_id = ? AND subject_type = ? AND subject_id = ? AND revoked_unix = 0 AND not_before_unix <= ? AND (expires_unix = 0 OR expires_unix > ?)", scopeID, SubjectTypeUser, userID, now, now).
		Find(&actions)
	return areaRoleFromActions(actions), err
}

type AreaMember struct {
	UserID      int64
	Role        AreaRole
	ExpiresUnix timeutil.TimeStamp
}

// FindAreaMembers returns the people with a live grant, in the order they were added.
func FindAreaMembers(ctx context.Context, scopeID int64, now timeutil.TimeStamp) ([]*AreaMember, error) {
	var grants []*Grant
	if err := db.GetEngine(ctx).
		Where("scope_id = ? AND subject_type = ? AND revoked_unix = 0 AND not_before_unix <= ? AND (expires_unix = 0 OR expires_unix > ?)", scopeID, SubjectTypeUser, now, now).
		Asc("id").Find(&grants); err != nil {
		return nil, err
	}
	actions := make(map[int64][]Action)
	members := make([]*AreaMember, 0, len(grants))
	for _, grant := range grants {
		if _, seen := actions[grant.SubjectID]; !seen {
			members = append(members, &AreaMember{UserID: grant.SubjectID, ExpiresUnix: grant.ExpiresUnix})
		}
		actions[grant.SubjectID] = append(actions[grant.SubjectID], grant.Action)
	}
	for _, member := range members {
		member.Role = areaRoleFromActions(actions[member.UserID])
	}
	return members, nil
}

// FindUnrevokedUserGrants also returns grants that have expired, so replacing a role leaves nothing behind.
func FindUnrevokedUserGrants(ctx context.Context, scopeID, userID int64) ([]*Grant, error) {
	var grants []*Grant
	return grants, db.GetEngine(ctx).Where("scope_id = ? AND subject_type = ? AND subject_id = ? AND revoked_unix = 0", scopeID, SubjectTypeUser, userID).Find(&grants)
}
