// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// Environment
// swagger:response Environment
type swaggerResponseEnvironment struct {
	// in:body
	Body api.Environment `json:"body"`
}

// EnvironmentList
// swagger:response EnvironmentList
type swaggerResponseEnvironmentList struct {
	// in:body
	Body []api.Environment `json:"body"`
}

// EnvironmentValues
// swagger:response EnvironmentValues
type swaggerResponseEnvironmentValues struct {
	// in:body
	Body api.EnvironmentValues `json:"body"`
}

// EnvironmentRevisionList
// swagger:response EnvironmentRevisionList
type swaggerResponseEnvironmentRevisionList struct {
	// in:body
	Body []api.EnvironmentRevision `json:"body"`
}

// EnvironmentAccessList
// swagger:response EnvironmentAccessList
type swaggerResponseEnvironmentAccessList struct {
	// in:body
	Body []api.EnvironmentAccess `json:"body"`
}

// EnvironmentToken
// swagger:response EnvironmentToken
type swaggerResponseEnvironmentToken struct {
	// in:body
	Body api.EnvironmentToken `json:"body"`
}

// EnvironmentTokenList
// swagger:response EnvironmentTokenList
type swaggerResponseEnvironmentTokenList struct {
	// in:body
	Body []api.EnvironmentToken `json:"body"`
}

// PendingDeploymentList
// swagger:response PendingDeploymentList
type swaggerResponsePendingDeploymentList struct {
	// in:body
	Body []api.PendingDeployment `json:"body"`
}
