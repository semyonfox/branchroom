// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// PullPreview
// swagger:response PullPreview
type swaggerResponsePullPreview struct {
	// in:body
	Body api.PullPreview `json:"body"`
}
