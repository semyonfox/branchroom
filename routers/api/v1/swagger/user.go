// Copyright 2017 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import (
	activities_model "gitea.dev/models/activities"
	api "gitea.dev/modules/structs"
)

// User
// swagger:response User
type swaggerResponseUser struct {
	// in:body
	Body api.User `json:"body"`
}

// UserList
// swagger:response UserList
type swaggerResponseUserList struct {
	// in:body
	Body []api.User `json:"body"`
}

// EmailList
// swagger:response EmailList
type swaggerResponseEmailList struct {
	// in:body
	Body []api.Email `json:"body"`
}

// swagger:model EditUserOption
type swaggerModelEditUserOption struct {
	// in:body
	Options api.EditUserOption
}

// UserHeatmapData
// swagger:response UserHeatmapData
type swaggerResponseUserHeatmapData struct {
	// in:body
	Body []activities_model.UserHeatmapData `json:"body"`
}

// UserSettings
// swagger:response UserSettings
type swaggerResponseUserSettings struct {
	// in:body
	Body api.UserSettings `json:"body"`
}

// BadgeList
// swagger:response BadgeList
type swaggerResponseBadgeList struct {
	// in:body
	Body []api.Badge `json:"body"`
}

// Inbox
// swagger:response Inbox
type swaggerResponseInbox struct {
	// in:body
	Body api.Inbox `json:"body"`
}

// InboxStateResults
// swagger:response InboxStateResults
type swaggerResponseInboxStateResults struct {
	// in:body
	Body []api.InboxStateResult `json:"body"`
}

// SuccessorOverview
// swagger:response SuccessorOverview
type swaggerResponseSuccessorOverview struct {
	// in:body
	Body api.SuccessorOverview `json:"body"`
}
