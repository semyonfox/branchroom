// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package lfs

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	auth_model "gitea.dev/models/auth"
	git_model "gitea.dev/models/git"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/httplib"
	lfs_module "gitea.dev/modules/lfs"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/privatearea"
)

const privateRefMessage = "Branch names that start with private/ are kept for private branches, so nothing was saved."

func isPrivateRef(ctx *context.Context, repo *repo_model.Repository, ref *lfs_module.Reference) bool {
	if !setting.Branchroom.PrivateAreas || repo.IsPrivateArea() || ref == nil || !strings.HasPrefix(ref.Name, "refs/heads/private/") {
		return false
	}
	return !git.IsReferenceExist(ctx, repo, ref.Name) // an older public branch may still have such a name
}

// privateContext points the client at the hidden repository of an area, with a token for only that repository.
func privateContext(ctx *context.Context, area *privatearea.View, operation string) (*requestContext, error) {
	opts := AuthTokenOptions{Op: operation, UserID: ctx.Doer.ID, RepoID: area.Hidden.ID}
	if ctx.Doer.ExtDoerData != nil {
		opts.UserExtDoerData = ctx.Doer.ExtDoerData.EncodeToString()
	}
	token, err := GetLFSAuthTokenWithBearer(opts)
	if err != nil {
		return nil, err
	}
	return &requestContext{
		User: area.Hidden.OwnerName, Repo: area.Hidden.Name, Authorization: token,
		RepoGitURL: httplib.GuessCurrentAppURL(ctx) + url.PathEscape(area.Hidden.OwnerName) + "/" + url.PathEscape(area.Hidden.Name+".git"),
	}, nil
}

// privateUpload keeps the large files of a private branch out of the public repository.
// Git LFS uploads them before it pushes the branch, so the push itself is too late to say no.
func privateUpload(ctx *context.Context, rc *requestContext, br *lfs_module.BatchRequest) *requestContext {
	if !setting.Branchroom.PrivateAreas || br.Operation != "upload" {
		return rc
	}
	parent, err := repo_model.GetRepositoryByOwnerAndName(ctx, rc.User, rc.Repo)
	if err != nil || parent.IsPrivateArea() || !repo_model.DoerTokenAllowsRepo(ctx, ctx.Doer, parent) {
		return rc // the ordinary path answers
	}
	mode := util.Iif(ctx.IsSigned, perm_model.AccessModeRead, perm_model.AccessModeWrite)
	if !authenticate(ctx, parent, rc.Authorization, true, mode) {
		return rc
	}
	context.CheckRepoScopedToken(ctx, auth_model.Write)
	if ctx.Written() {
		return nil
	}
	areas, err := privatearea.FindBranchAreas(ctx, parent, ctx.Doer)
	if err != nil {
		log.Error("privateUpload: %v", err)
		writeStatus(ctx, http.StatusInternalServerError)
		return nil
	}

	if isPrivateRef(ctx, parent, br.Ref) {
		if len(areas) == 0 {
			if getAuthenticatedRepository(ctx, rc, false, perm_model.AccessModeWrite, auth_model.Write) != nil {
				writeStatusMessage(ctx, http.StatusUnprocessableEntity, privateRefMessage)
			}
			return nil
		}
		area, err := privatearea.ResolveRef(ctx, areas, br.Ref.Name)
		if err == nil {
			rc, err = privateContext(ctx, area, br.Operation)
		}
		if errors.Is(err, util.ErrInvalidArgument) {
			writeStatusMessage(ctx, http.StatusUnprocessableEntity, err.Error())
			return nil
		} else if err != nil {
			log.Error("privateUpload: %v", err)
			writeStatus(ctx, http.StatusInternalServerError)
			return nil
		}
		return rc
	}

	if len(areas) == 0 {
		return rc
	}
	if br.Ref == nil || br.Ref.Name == "" {
		writeStatusMessage(ctx, http.StatusUnprocessableEntity, "This version of Git LFS doesn't say which branch the files are for. Update it, so that private files can't become public.")
		return nil
	}
	private, err := findPrivateObjects(ctx, areas, parent, br)
	if err != nil {
		log.Error("privateUpload: %v", err)
		writeStatus(ctx, http.StatusInternalServerError)
		return nil
	} else if len(private) > 0 {
		writeStatusMessage(ctx, http.StatusUnprocessableEntity, "These files belong to a private branch. Use Publish on the private pull request to make them public.")
		return nil
	}
	return rc
}

// findPrivateObjects maps the requested objects the public repository lacks to the area that has them.
func findPrivateObjects(ctx *context.Context, areas []*privatearea.View, parent *repo_model.Repository, br *lfs_module.BatchRequest) (map[string]*privatearea.View, error) {
	oids := make([]string, 0, len(br.Objects))
	for _, p := range br.Objects {
		if p.IsValid() {
			oids = append(oids, p.Oid)
		}
	}
	public, err := git_model.GetLFSMetaObjectsByOids(ctx, parent.ID, oids)
	if err != nil {
		return nil, err
	}
	found := make(map[string]*privatearea.View)
	for _, area := range areas {
		metas, err := git_model.GetLFSMetaObjectsByOids(ctx, area.Hidden.ID, oids)
		if err != nil {
			return nil, err
		}
		for oid := range metas {
			if public[oid] == nil {
				found[oid] = area
			}
		}
	}
	return found, nil
}

// privateDownloads adds the private objects doer may read to metas, and returns where the client finds each of them.
func privateDownloads(ctx *context.Context, parent *repo_model.Repository, br *lfs_module.BatchRequest, metas map[string]*git_model.LFSMetaObject) (map[string]*requestContext, error) {
	if !setting.Branchroom.PrivateAreas || br.Operation != "download" || ctx.Doer == nil {
		return map[string]*requestContext{}, nil
	}
	areas, err := privatearea.FindBranchAreas(ctx, parent, ctx.Doer)
	if err != nil || len(areas) == 0 {
		return nil, err
	}
	private, err := findPrivateObjects(ctx, areas, parent, br)
	if err != nil {
		return nil, err
	}
	contexts := make(map[string]*requestContext, len(private))
	for oid, area := range private {
		meta, err := git_model.GetLFSMetaObjectByOid(ctx, area.Hidden.ID, oid)
		if err != nil {
			return nil, err
		}
		metas[oid] = meta
		if contexts[oid], err = privateContext(ctx, area, br.Operation); err != nil {
			return nil, err
		}
	}
	return contexts, nil
}
