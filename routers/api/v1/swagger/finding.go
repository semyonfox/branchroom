// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// Finding
// swagger:response Finding
type swaggerFinding struct {
	// in:body
	Body api.Finding `json:"body"`
}

// FindingList
// swagger:response FindingList
type swaggerFindingList struct {
	// in:body
	Body []api.Finding `json:"body"`
}

// SARIFUpload
// swagger:response SARIFUpload
type swaggerSARIFUpload struct {
	// in:body
	Body api.SARIFUpload `json:"body"`
}

// SARIFUploadStatus
// swagger:response SARIFUploadStatus
type swaggerSARIFUploadStatus struct {
	// in:body
	Body api.SARIFUploadStatus `json:"body"`
}
