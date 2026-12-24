// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/privatearea"
)

const (
	tplPrivateAreas templates.TplName = "repo/private/areas"

	maxPrivateItemsShown = 20
)

type privateAreaData struct {
	*privatearea.View
	Items     issues_model.IssueList
	HasMore   bool
	Branches  []*git_model.Branch
	People    []*privatePerson
	CanManage bool
}

type privatePerson struct {
	*branchroom_model.AreaMember
	User *user_model.User
}

// preparePrivateItems shows private issues or pull requests above the ordinary list.
// They stay out of the list itself, so counts, filters and exports can't pick them up.
func preparePrivateItems(ctx *context.Context, isPull bool) {
	views, err := privatearea.FindVisible(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	areas := make([]*privateAreaData, 0, len(views))
	for _, view := range views {
		items, err := issues_model.Issues(ctx, &issues_model.IssuesOptions{
			Paginator: &db.ListOptions{PageSize: maxPrivateItemsShown + 1},
			RepoIDs:   []int64{view.Hidden.ID},
			IsClosed:  optional.Some(false),
			IsPull:    optional.Some(isPull),
		})
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		data := &privateAreaData{View: view, HasMore: len(items) > maxPrivateItemsShown}
		data.Items = items[:min(len(items), maxPrivateItemsShown)]
		areas = append(areas, data)
	}
	ctx.Data["PrivateAreas"] = areas
	if !isPull {
		if err := preparePrivateReportReaders(ctx); err != nil {
			ctx.ServerErrorAuto(err)
		}
	}
}

// preparePrivateFolders shows people in a private folder where it belongs. The folder isn't part of any public commit.
func preparePrivateFolders(ctx *context.Context) {
	views, err := privatearea.FindVisible(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["PrivateFolders"] = slices.DeleteFunc(views, func(view *privatearea.View) bool {
		if view.Kind != branchroom_model.AreaKindFolder {
			return true
		}
		return ctx.Repo.TreePath != "" && path.Dir(view.FolderPath) != ctx.Repo.TreePath
	})
}

func preparePrivateBranches(ctx *context.Context) {
	views, err := privatearea.FindBranchAreas(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	areas := make([]*privateAreaData, 0, len(views))
	for _, view := range views {
		data := &privateAreaData{View: view}
		if data.Branches, err = findPrivateBranches(ctx, view.Hidden); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		areas = append(areas, data)
	}
	ctx.Data["PrivateAreas"] = areas
}

func findPrivateBranches(ctx *context.Context, hidden *repo_model.Repository) ([]*git_model.Branch, error) {
	branches, err := db.Find[git_model.Branch](ctx, git_model.FindBranchOptions{RepoID: hidden.ID, IsDeletedBranch: optional.Some(false), OrderBy: "commit_time DESC", ListOptions: db.ListOptionsAll})
	return slices.DeleteFunc(branches, func(branch *git_model.Branch) bool { return !strings.HasPrefix(branch.Name, "private/") }), err
}

// PrivateAreas is the one place to turn private areas on and to see who is in them.
func PrivateAreas(ctx *context.Context) {
	repo := ctx.Repo.Repository
	views, err := privatearea.FindManageable(ctx, repo, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	canTurnOn, err := privatearea.CanTurnOn(ctx, repo, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if len(views) == 0 && !canTurnOn {
		ctx.NotFound()
		return
	}
	areas := make([]*privateAreaData, 0, len(views))
	for _, view := range views {
		data := &privateAreaData{View: view}
		if data.CanManage, err = privatearea.CanManage(ctx, repo, view.Area, ctx.Doer); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		members, err := branchroom_model.FindAreaMembers(ctx, view.ScopeID, timeutil.TimeStampNow())
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		for _, member := range members {
			_, user, err := user_model.GetPossibleUserByID(ctx, member.UserID)
			if errors.Is(err, util.ErrNotExist) {
				continue
			} else if err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			data.People = append(data.People, &privatePerson{AreaMember: member, User: user})
		}
		if view.Kind == branchroom_model.AreaKindBranch {
			if data.Branches, err = findPrivateBranches(ctx, view.Hidden); err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
		}
		areas = append(areas, data)
	}
	if canTurnOn {
		if err := preparePrivateReportReaders(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
	}
	ctx.Data["Title"] = ctx.Tr("repo.private")
	ctx.Data["PrivateAreas"] = areas
	ctx.Data["CanTurnOnPrivateAreas"] = canTurnOn
	ctx.HTML(http.StatusOK, tplPrivateAreas)
}

func privateAreaExpiry(ctx *context.Context) (timeutil.TimeStamp, error) {
	value := ctx.FormTrim("expires")
	if value == "" {
		return 0, nil
	}
	day, err := time.ParseInLocation("2006-01-02", value, time.Local)
	if err != nil {
		return 0, util.NewInvalidArgumentErrorf("Choose what they can do and an end date in the future.")
	}
	return timeutil.TimeStamp(day.AddDate(0, 0, 1).Unix()), nil // access lasts through the chosen day
}

func findPeople(ctx *context.Context, names string) ([]*user_model.User, error) {
	var people []*user_model.User
	for _, name := range strings.FieldsFunc(names, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' }) {
		person, err := user_model.GetUserByName(ctx, strings.TrimPrefix(name, "@"))
		if errors.Is(err, util.ErrNotExist) || err == nil && !user_model.IsUserVisibleToViewer(ctx, person, ctx.Doer) {
			return nil, util.NewInvalidArgumentErrorf("There is no user called %s.", name)
		} else if err != nil {
			return nil, err
		}
		people = append(people, person)
	}
	return people, nil
}

// finishPrivateAreaPost returns to the list with what went wrong, if anything did.
func finishPrivateAreaPost(ctx *context.Context, err error) {
	switch {
	case err == nil:
		ctx.Flash.Success(ctx.Tr("repo.private.saved"))
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.Flash.Error(err.Error())
	case errors.Is(err, util.ErrNotExist):
		ctx.NotFound()
		return
	default:
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Redirect(ctx.Repo.RepoLink + "/-/private")
}

func PrivateAreaCreate(ctx *context.Context) {
	finishPrivateAreaPost(ctx, func() error {
		people, err := findPeople(ctx, ctx.FormString("people"))
		if err != nil {
			return err
		}
		expires, err := privateAreaExpiry(ctx)
		if err != nil {
			return err
		}
		folder := ""
		if ctx.FormString("kind") == string(branchroom_model.AreaKindFolder) {
			if folder = ctx.FormTrim("folder_path"); folder == "" {
				return util.NewInvalidArgumentErrorf("Give the folder a plain path inside the repository, such as internal/notes.")
			}
		}
		area, err := privatearea.Create(ctx, ctx.Repo.Repository, ctx.Doer, privatearea.CreateOptions{
			Name: ctx.FormTrim("name"), FolderPath: folder, People: people, Role: branchroom_model.AreaRole(ctx.FormString("role")), ExpiresUnix: expires,
		})
		if err != nil || folder == "" {
			return err
		}
		if public, err := privatearea.FolderWasPublic(ctx, ctx.Repo.Repository, area.FolderPath); err != nil {
			return err
		} else if public {
			ctx.Flash.Warning(ctx.Tr("repo.private.folder_was_public", area.FolderPath))
		}
		return nil
	}())
}

func managedArea(ctx *context.Context) (*branchroom_model.Area, error) {
	area, err := branchroom_model.GetAreaByRepoIDAndID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("areaID"))
	if err != nil {
		return nil, err
	}
	if allowed, err := privatearea.CanManage(ctx, ctx.Repo.Repository, area, ctx.Doer); err != nil {
		return nil, err
	} else if !allowed {
		return nil, util.NewNotExistErrorf("private area does not exist")
	}
	return area, nil
}

func PrivateAreaSetPerson(ctx *context.Context) {
	finishPrivateAreaPost(ctx, func() error {
		area, err := managedArea(ctx)
		if err != nil {
			return err
		}
		people, err := findPeople(ctx, ctx.FormString("people"))
		if err != nil {
			return err
		} else if len(people) == 0 {
			return util.NewInvalidArgumentErrorf("Name at least one person.")
		}
		expires, err := privateAreaExpiry(ctx)
		if err != nil {
			return err
		}
		for _, person := range people {
			if err := privatearea.SetPerson(ctx, ctx.Repo.Repository, area, ctx.Doer, person, branchroom_model.AreaRole(ctx.FormString("role")), expires); err != nil {
				return err
			}
		}
		return nil
	}())
}

func PrivateAreaRemovePerson(ctx *context.Context) {
	finishPrivateAreaPost(ctx, func() error {
		area, err := managedArea(ctx)
		if err != nil {
			return err
		}
		return privatearea.RemovePerson(ctx, area, ctx.Doer, ctx.FormInt64("user_id"))
	}())
}

func PrivateAreaDelete(ctx *context.Context) {
	finishPrivateAreaPost(ctx, func() error {
		area, err := managedArea(ctx)
		if err != nil {
			return err
		}
		if ctx.FormTrim("confirm") != area.Name {
			return util.NewInvalidArgumentErrorf("Type the name of the private area to delete it.")
		}
		return privatearea.Delete(ctx, area, ctx.Doer)
	}())
}
