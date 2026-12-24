// Copyright 2017 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package misc

import (
	"net/http"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/services/context"
)

// Version shows the version of the Gitea server
func Version(ctx *context.APIContext) {
	// swagger:operation GET /version miscellaneous getVersion
	// ---
	// summary: Returns the version of the Gitea application
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/ServerVersion"
	ctx.JSON(http.StatusOK, &structs.ServerVersion{Version: setting.APIVersion(), ProductVersion: setting.AppVer})
}

// Meta exists because GitHub clients, like github/codeql-action, ask it which kind of server they talk to
func Meta(ctx *context.APIContext) {
	ctx.JSON(http.StatusOK, map[string]any{})
}
