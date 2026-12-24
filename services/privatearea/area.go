// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package privatearea keeps private branches, pull requests, issues and folders of a repository in
// hidden repositories, and shows them inside the public one only to the people named on them.
package privatearea

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	audit_model "gitea.dev/models/audit"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/models/webhook"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	audit_service "gitea.dev/services/audit"
	branchroom_service "gitea.dev/services/branchroom"
	repo_service "gitea.dev/services/repository"
)

func ensureHolder(ctx context.Context) (*user_model.User, error) {
	holder, err := user_model.GetUserByName(ctx, repo_model.PrivateAreaOwner)
	if err == nil {
		if !holder.IsTypeBot() {
			return nil, fmt.Errorf("ensureHolder: the account %q belongs to a person, rename it first", repo_model.PrivateAreaOwner)
		}
		return holder, nil
	} else if !errors.Is(err, util.ErrNotExist) {
		return nil, err
	}
	rands, err := user_model.GetUserSalt()
	if err != nil {
		return nil, err
	}
	// written directly because the name is reserved, which CreateUser refuses for everyone
	holder = &user_model.User{
		Name:                         repo_model.PrivateAreaOwner,
		LowerName:                    repo_model.PrivateAreaOwner,
		Email:                        repo_model.PrivateAreaOwner + "@" + setting.Service.NoReplyAddress,
		Type:                         user_model.UserTypeBot,
		Visibility:                   structs.VisibleTypePrivate,
		KeepEmailPrivate:             true,
		KeepActivityPrivate:          true,
		EmailNotificationsPreference: user_model.EmailNotificationsDisabled,
		IsActive:                     true,
		ProhibitLogin:                true,
		MaxRepoCreation:              math.MaxInt32,
		Rands:                        rands,
	}
	holder.AvatarEmail = holder.Email
	if err := db.Insert(ctx, holder); err != nil {
		return nil, fmt.Errorf("ensureHolder: %w", err)
	}
	return holder, nil
}

// CanTurnOn reports whether doer may create private areas in a repository.
func CanTurnOn(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) (bool, error) {
	if !setting.Branchroom.PrivateAreas || doer == nil || repo.IsPrivateArea() || repo.IsMirror || repo.IsArchived || repo.IsEmpty {
		return false, nil
	}
	permission, err := access_model.GetIndividualUserRepoPermission(ctx, repo, doer)
	return err == nil && permission.IsAdmin(), err
}

// CanManage reports whether doer may change who sees an area. A repository admin nobody named can't.
func CanManage(ctx context.Context, parent *repo_model.Repository, area *branchroom_model.Area, doer *user_model.User) (bool, error) {
	if doer.IsAdmin {
		return true, nil
	}
	role, err := branchroom_model.GetAreaRole(ctx, area.ScopeID, doer.ID, timeutil.TimeStampNow())
	if err != nil || role == "" {
		return false, err
	}
	permission, err := access_model.GetIndividualUserRepoPermission(ctx, parent, doer)
	return err == nil && permission.IsAdmin(), err
}

type CreateOptions struct {
	Name        string
	FolderPath  string // makes it a private folder instead of private branches
	People      []*user_model.User
	Role        branchroom_model.AreaRole
	ExpiresUnix timeutil.TimeStamp
}

func Create(ctx context.Context, parent *repo_model.Repository, doer *user_model.User, opts CreateOptions) (_ *branchroom_model.Area, err error) {
	if allowed, err := CanTurnOn(ctx, parent, doer); err != nil {
		return nil, err
	} else if !allowed {
		return nil, util.NewNotExistErrorf("private areas are not available")
	}
	if !branchroom_model.IsAreaNameValid(opts.Name) {
		return nil, util.NewInvalidArgumentErrorf("Use letters, numbers, dashes and underscores for the name, at most 100.")
	}
	if len(opts.People) == 0 {
		return nil, util.NewInvalidArgumentErrorf("Name at least one person.")
	}
	kind := branchroom_model.AreaKindBranch
	if opts.FolderPath != "" {
		kind = branchroom_model.AreaKindFolder
		if opts.FolderPath, err = cleanFolderPath(opts.FolderPath); err != nil {
			return nil, err
		}
	}
	areas, err := branchroom_model.FindAreasByRepoID(ctx, parent.ID)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(areas, func(area *branchroom_model.Area) bool {
		return area.CreatedByID == doer.ID && strings.EqualFold(area.Name, opts.Name) // someone else's area must not be given away
	}) {
		return nil, util.NewInvalidArgumentErrorf("You already have a private area with this name.")
	}
	if kind == branchroom_model.AreaKindBranch {
		out, _, err := gitcmd.NewCommand("for-each-ref", "--count=1", "--format=%(refname)", "refs/heads/private").WithRepo(parent).RunStdString(ctx)
		if err != nil {
			return nil, err
		}
		if out != "" {
			return nil, util.NewInvalidArgumentErrorf("Rename the branches that start with \"private\" first. That name is where private branches go.")
		}
	}

	holder, err := ensureHolder(ctx)
	if err != nil {
		return nil, err
	}
	key, err := branchroom_model.NewWorkspaceRouteKey()
	if err != nil {
		return nil, err
	}
	hidden, err := repo_service.CreateRepositoryDirectly(ctx, holder, holder, repo_service.CreateRepoOptions{
		Name: key, IsPrivate: true, DefaultBranch: parent.DefaultBranch, ObjectFormatName: parent.ObjectFormatName, TrustModel: parent.TrustModel,
	}, true)
	if err != nil {
		return nil, fmt.Errorf("Create: %w", err)
	}
	defer func() {
		if err != nil {
			if cleanupErr := repo_service.DeleteRepositoryDirectly(context.WithoutCancel(ctx), hidden.ID); cleanupErr != nil {
				log.Error("Create: delete the hidden repository %d after a failure: %v", hidden.ID, cleanupErr)
			}
		}
	}()
	if err = setUpHiddenRepository(ctx, parent, hidden, holder); err != nil {
		return nil, err
	}

	area := &branchroom_model.Area{RepoID: parent.ID, HiddenRepoID: hidden.ID, Name: opts.Name, Kind: kind, FolderPath: opts.FolderPath, CreatedByID: doer.ID}
	if err = db.WithTx(ctx, func(ctx context.Context) error {
		scope := &branchroom_model.Scope{
			Kind: branchroom_model.ScopeKindRepository, RepoID: hidden.ID, Name: opts.Name, State: branchroom_model.ScopeStateActive,
			OwnerType: branchroom_model.ScopeOwnerTypeUser, OwnerID: doer.ID, CreatedByID: doer.ID,
		}
		if err := branchroom_model.InsertScope(ctx, scope); err != nil {
			return err
		}
		area.ScopeID = scope.ID
		if err := db.Insert(ctx, area); err != nil {
			return err
		}
		return audit(ctx, area, doer, branchroom_model.ActionManagePolicy, "private_area_created", audit_model.PrivateAreaCreate)
	}); err != nil {
		return nil, err
	}
	for _, person := range opts.People {
		role := opts.Role
		if person.ID == doer.ID && kind == branchroom_model.AreaKindBranch {
			role = branchroom_model.AreaRolePublish // whoever starts it must be able to finish it
		}
		if err = SetPerson(ctx, parent, area, doer, person, role, opts.ExpiresUnix); err != nil {
			return nil, err
		}
	}
	if kind == branchroom_model.AreaKindBranch {
		if err = SyncPublic(ctx, parent, area); err != nil {
			return nil, err
		}
	}
	return area, nil
}

func cleanFolderPath(folder string) (string, error) {
	cleaned := path.Clean(strings.Trim(strings.TrimSpace(folder), "/"))
	if cleaned == "." || len(cleaned) > 255 || strings.ContainsAny(cleaned, "\\\x00\n\r*?[]!#") {
		return "", util.NewInvalidArgumentErrorf("Give the folder a plain path inside the repository, such as internal/notes.")
	}
	for part := range strings.SplitSeq(cleaned, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return "", util.NewInvalidArgumentErrorf("Give the folder a plain path inside the repository, such as internal/notes.")
		}
	}
	return cleaned, nil
}

func setUpHiddenRepository(ctx context.Context, parent, hidden *repo_model.Repository, holder *user_model.User) error {
	if err := parent.LoadUnits(ctx); err != nil {
		return err
	}
	units := make([]repo_model.RepoUnit, 0, 4)
	for _, parentUnit := range parent.Units {
		switch parentUnit.Type {
		case unit.TypeIssues, unit.TypePullRequests, unit.TypeActions:
			units = append(units, repo_model.RepoUnit{RepoID: hidden.ID, Type: parentUnit.Type, Config: parentUnit.Config})
		}
	}
	units = append(units, repo_model.RepoUnit{RepoID: hidden.ID, Type: unit.TypeCode})
	for _, tp := range []unit.Type{unit.TypeIssues, unit.TypePullRequests} { // private work needs both even where the repository switched them off
		if !slices.ContainsFunc(units, func(u repo_model.RepoUnit) bool { return u.Type == tp }) {
			newUnit := repo_model.RepoUnit{RepoID: hidden.ID, Type: tp, Config: &repo_model.IssuesConfig{EnableTimetracker: false, EnableDependencies: true}}
			if tp == unit.TypePullRequests {
				newUnit = repo_model.DefaultPullRequestsUnit(hidden.ID)
			}
			units = append(units, newUnit)
		}
	}
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", hidden.ID).Delete(new(repo_model.RepoUnit)); err != nil {
			return err
		}
		if err := db.Insert(ctx, units); err != nil {
			return err
		}
		// an administrator's default webhooks must not hear about private work
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", hidden.ID).Delete(new(webhook.Webhook)); err != nil {
			return err
		}
		return repo_model.WatchRepoAuto(ctx, holder, hidden, false)
	}); err != nil {
		return fmt.Errorf("setUpHiddenRepository: %w", err)
	}
	hidden.Units = nil
	// the publishing guard recognises private commits by finding them here, so a deleted branch must leave them behind
	return gitcmd.NewCommand("config", "gc.pruneExpire", "never").WithRepo(hidden).Run(ctx)
}

// SetPerson adds a person or replaces what they may do.
func SetPerson(ctx context.Context, parent *repo_model.Repository, area *branchroom_model.Area, doer, person *user_model.User, role branchroom_model.AreaRole, expires timeutil.TimeStamp) error {
	actions := role.Actions()
	if actions == nil || expires != 0 && expires <= timeutil.TimeStampNow() {
		return util.NewInvalidArgumentErrorf("Choose what they can do and an end date in the future.")
	}
	if !person.IsIndividual() {
		return util.NewInvalidArgumentErrorf("Only people can be named, not organisations or bots.")
	}
	permission, err := access_model.GetIndividualUserRepoPermission(ctx, parent, person)
	if err != nil {
		return err
	}
	if !permission.CanRead(unit.TypeCode) {
		return util.NewInvalidArgumentErrorf("%s can't read this repository yet. Give them access to it first.", person.Name)
	}
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := revokeGrants(ctx, area, doer, person.ID); err != nil {
			return err
		}
		for _, action := range actions {
			if err := branchroom_model.InsertGrant(ctx, &branchroom_model.Grant{
				ScopeID: area.ScopeID, SubjectType: branchroom_model.SubjectTypeUser, SubjectID: person.ID, Action: action, ExpiresUnix: expires, CreatedByID: doer.ID,
			}); err != nil {
				return err
			}
		}
		ends := "none"
		if expires != 0 {
			ends = expires.FormatDate()
		}
		return audit(ctx, area, doer, branchroom_model.ActionManagePolicy, "private_area_person_set", audit_model.PrivateAreaPersonSet, "person", person.Name, "role", role, "ends", ends)
	}); err != nil {
		return err
	}
	return SyncPeople(ctx, area)
}

func RemovePerson(ctx context.Context, area *branchroom_model.Area, doer *user_model.User, personID int64) error {
	members, err := branchroom_model.FindAreaMembers(ctx, area.ScopeID, timeutil.TimeStampNow())
	if err != nil {
		return err
	}
	if len(members) == 1 && members[0].UserID == personID {
		return util.NewInvalidArgumentErrorf("This is the last person. Add someone else first, or delete the private area.")
	}
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := revokeGrants(ctx, area, doer, personID); err != nil {
			return err
		}
		name := strconv.FormatInt(personID, 10)
		if person, err := user_model.GetUserByID(ctx, personID); err == nil {
			name = person.Name
		} else if !user_model.IsErrUserNotExist(err) {
			return err
		}
		return audit(ctx, area, doer, branchroom_model.ActionManagePolicy, "private_area_person_removed", audit_model.PrivateAreaPersonRemove, "person", name)
	}); err != nil {
		return err
	}
	return SyncPeople(ctx, area)
}

func revokeGrants(ctx context.Context, area *branchroom_model.Area, doer *user_model.User, personID int64) error {
	grants, err := branchroom_model.FindUnrevokedUserGrants(ctx, area.ScopeID, personID)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		if err := branchroom_model.RevokeGrant(ctx, grant.ID, doer.ID, timeutil.TimeStampNow()); err != nil {
			return err
		}
	}
	return nil
}

// SyncPeople mirrors the live grants into Gitea's collaborators, which its reviewer, assignee and notification lists read.
// Access itself never depends on these rows.
func SyncPeople(ctx context.Context, area *branchroom_model.Area) error {
	hidden, err := repo_model.GetRepositoryByID(ctx, area.HiddenRepoID)
	if err != nil {
		return err
	}
	members, err := branchroom_model.FindAreaMembers(ctx, area.ScopeID, timeutil.TimeStampNow())
	if err != nil {
		return err
	}
	keep := make(map[int64]bool, len(members))
	for _, member := range members {
		person, err := user_model.GetUserByID(ctx, member.UserID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		permission, err := access_model.GetIndividualUserRepoPermission(ctx, hidden, person)
		if err != nil {
			return err
		}
		if !permission.CanRead(unit.TypeCode) {
			continue
		}
		keep[person.ID] = true
		mode := perm_model.AccessModeRead
		if member.Role.CanWrite() {
			mode = perm_model.AccessModeWrite
		}
		isNew := false
		if collaborator, err := repo_model.IsCollaborator(ctx, hidden.ID, person.ID); err != nil {
			return err
		} else if !collaborator {
			isNew = true
		}
		if err := repo_service.AddOrUpdateCollaborator(ctx, hidden, person, mode); err != nil {
			return err
		}
		if isNew {
			if err := repo_model.WatchRepoAuto(ctx, person, hidden, true); err != nil {
				return err
			}
		}
	}
	collaborators, _, err := repo_model.GetCollaborators(ctx, &repo_model.FindCollaborationOptions{RepoID: hidden.ID})
	if err != nil {
		return err
	}
	for _, collaborator := range collaborators {
		if !keep[collaborator.Collaboration.UserID] {
			if err := repo_service.DeleteCollaboration(ctx, hidden, collaborator.User); err != nil {
				return err
			}
		}
	}
	return nil
}

// SyncAllPeople drops the leftovers of access that ended by itself, on its date or with access to the public repository.
func SyncAllPeople(ctx context.Context) error {
	var areas []*branchroom_model.Area
	if err := db.GetEngine(ctx).Find(&areas); err != nil {
		return err
	}
	var errs []error
	for _, area := range areas {
		if err := SyncPeople(ctx, area); err != nil {
			errs = append(errs, fmt.Errorf("SyncAllPeople: area %d: %w", area.ID, err))
		}
	}
	return errors.Join(errs...)
}

// Delete removes the hidden repository with everything in it. Only the audit trail stays.
func Delete(ctx context.Context, area *branchroom_model.Area, doer *user_model.User) error {
	return globallock.LockAndDo(ctx, branchroom_service.PublishLockKey(area.RepoID), func(ctx context.Context) error { // a publish under way finishes and is recorded first
		if err := audit(ctx, area, doer, branchroom_model.ActionManagePolicy, "private_area_deleted", audit_model.PrivateAreaDelete); err != nil {
			return err
		}
		return repo_service.DeleteRepositoryDirectly(ctx, area.HiddenRepoID)
	})
}

// audit writes the area's own trail and the audit log administrators read
func audit(ctx context.Context, area *branchroom_model.Area, doer *user_model.User, action branchroom_model.Action, reason string, event audit_model.Action, metadata ...any) error {
	scope, err := branchroom_model.GetScopeByID(ctx, area.ScopeID)
	if err != nil {
		return err
	}
	_, err = branchroom_model.RecordDecisionAndAudit(ctx, scope, &branchroom_model.Decision{
		ScopeID: scope.ID, RepoID: scope.RepoID, ActorType: branchroom_model.ActorTypeUser, ActorID: doer.ID, Action: action,
		ResourceType: branchroom_model.ResourceTypeScope, ResourceID: "scope/" + strconv.FormatInt(scope.ID, 10), Surface: branchroom_model.SurfaceWeb,
		Result: branchroom_model.DecisionResultAllow, ReasonCode: reason, OrdinaryAllowed: true,
	})
	if err != nil {
		return err
	}
	parent, err := repo_model.GetRepositoryByID(ctx, area.RepoID)
	if err != nil {
		return err
	}
	hidden, err := repo_model.GetRepositoryByID(ctx, area.HiddenRepoID)
	if err != nil {
		return err
	}
	audit_service.RecordAs(ctx, doer, event, hidden, append([]any{"area", area.Name, "repository", parent.FullName()}, metadata...)...)
	return nil
}

// View is an area with its hidden repository, for someone allowed to see it.
type View struct {
	*branchroom_model.Area
	Hidden *repo_model.Repository
	Role   branchroom_model.AreaRole // empty for a site administrator nobody named
}

func (view *View) CanWrite() bool { return view.Role.CanWrite() }

// FindVisible returns the areas of a repository that doer may see, oldest first. It is the only way pages and Git learn about areas.
func FindVisible(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) ([]*View, error) {
	if !setting.Branchroom.PrivateAreas || doer == nil || doer.ID <= 0 {
		return nil, nil
	}
	areas, err := branchroom_model.FindAreasByRepoID(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	views := make([]*View, 0, len(areas))
	for _, area := range areas {
		role, err := branchroom_model.GetAreaRole(ctx, area.ScopeID, doer.ID, timeutil.TimeStampNow())
		if err != nil {
			return nil, err
		}
		if role == "" {
			continue // site administrators open areas from the manage page, not in every list
		}
		hidden, err := repo_model.GetRepositoryByID(ctx, area.HiddenRepoID)
		if err != nil {
			return nil, err
		}
		permission, err := access_model.GetIndividualUserRepoPermission(ctx, hidden, doer)
		if err != nil {
			return nil, err
		}
		if permission.CanRead(unit.TypeCode) {
			views = append(views, &View{Area: area, Hidden: hidden, Role: role})
		}
	}
	return views, nil
}

// FindBranchAreas narrows FindVisible to the areas that hold branches of this repository.
func FindBranchAreas(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) ([]*View, error) {
	views, err := FindVisible(ctx, repo, doer)
	return slices.DeleteFunc(views, func(view *View) bool { return view.Kind != branchroom_model.AreaKindBranch }), err
}

// FindManageable is FindVisible plus, for a site administrator, the areas nobody named them on.
func FindManageable(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) ([]*View, error) {
	views, err := FindVisible(ctx, repo, doer)
	if err != nil || !setting.Branchroom.PrivateAreas || !doer.IsAdmin {
		return views, err
	}
	areas, err := branchroom_model.FindAreasByRepoID(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	for _, area := range areas {
		if slices.ContainsFunc(views, func(view *View) bool { return view.ID == area.ID }) {
			continue
		}
		hidden, err := repo_model.GetRepositoryByID(ctx, area.HiddenRepoID)
		if err != nil {
			return nil, err
		}
		views = append(views, &View{Area: area, Hidden: hidden})
	}
	return views, nil
}

// FolderWasPublic reports whether the public history has files at the path, which a private folder can't take back.
func FolderWasPublic(ctx context.Context, repo *repo_model.Repository, folder string) (bool, error) {
	out, _, err := gitcmd.NewCommand("rev-list", "--max-count=1", "--all").AddDashesAndLiteralPaths(folder).WithRepo(repo).RunStdString(ctx)
	return out != "", err
}
