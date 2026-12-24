// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	api "gitea.dev/modules/structs"
	"gitea.dev/services/context"
	"gitea.dev/services/privatearea"
)

func ReqTopicsAllowed(ctx *context.APIContext) {
	if ctx.Repo.Repository.IsPrivateArea() {
		ctx.APIError(http.StatusForbidden, "Private areas cannot have topics")
	}
}

// ListPrivateAreas lists the private areas of a repository the caller may see
func ListPrivateAreas(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/private-areas repository repoListPrivateAreas
	// ---
	// summary: List the private areas of a repository that you were named in
	// description: The list is empty for everyone else, also when the repository has private areas.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PrivateAreaList"
	//   "404":
	//     "$ref": "#/responses/error"
	areas, err := privatearea.FindVisible(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	list := make([]*api.PrivateArea, 0, len(areas))
	for _, area := range areas {
		link := area.Hidden.CloneLinkGeneral(ctx)
		list = append(list, &api.PrivateArea{
			ID: area.ID, Name: area.Name, Kind: string(area.Kind), FolderPath: area.FolderPath, Role: string(area.Role),
			Repository: area.Hidden.FullName(), DefaultBranch: area.Hidden.DefaultBranch,
			HTMLURL: area.Hidden.HTMLURL(ctx), CloneURL: link.HTTPS, SSHURL: link.SSH,
		})
	}
	ctx.JSON(http.StatusOK, list)
}
