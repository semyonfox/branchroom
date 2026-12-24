// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeepProjectsReachable(t *testing.T) {
	type User struct {
		ID        int64  `xorm:"pk autoincr"`
		LowerName string `xorm:"UNIQUE NOT NULL"`
		Name      string `xorm:"UNIQUE NOT NULL"`
		Type      int
		IsActive  bool
	}
	type UserRedirect struct {
		ID             int64  `xorm:"pk autoincr"`
		LowerName      string `xorm:"UNIQUE(s) INDEX NOT NULL"`
		RedirectUserID int64
	}
	type UserSetting struct {
		ID           int64  `xorm:"pk autoincr"`
		UserID       int64  `xorm:"index unique(key_userid)"`
		SettingKey   string `xorm:"varchar(255) index unique(key_userid)"`
		SettingValue string `xorm:"text"`
	}
	type Repository struct {
		ID      int64 `xorm:"pk autoincr"`
		OwnerID int64
	}
	type BranchroomTokenIdentity struct {
		TokenID int64  `xorm:"pk"`
		Sponsor string `xorm:"VARCHAR(255)"`
	}
	x, cleanup := migrationtest.PrepareTestEnv(t, 0, new(User), new(UserRedirect), new(UserSetting), new(Repository), new(BranchroomTokenIdentity))
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	_, err := x.Insert(
		&User{LowerName: "brook", Name: "Brook", IsActive: true},
		&User{LowerName: "parked", Name: "parked"},
		&User{LowerName: "newcomer", Name: "newcomer"},
		&User{LowerName: "guild", Name: "guild", Type: 1},
		&UserRedirect{LowerName: "stream", RedirectUserID: 1},
		&Repository{OwnerID: 1}, &Repository{OwnerID: 2}, &Repository{OwnerID: 4},
		&BranchroomTokenIdentity{TokenID: 1, Sponsor: "brook"},
		&BranchroomTokenIdentity{TokenID: 2, Sponsor: "Stream"},
		&BranchroomTokenIdentity{TokenID: 3, Sponsor: "gone"},
		&BranchroomTokenIdentity{TokenID: 4},
	)
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, KeepProjectsReachable(t.Context(), x))
	}

	var identities []struct {
		Sponsor   string
		SponsorID int64
	}
	require.NoError(t, x.Table("branchroom_token_identity").Asc("token_id").Find(&identities))
	require.Len(t, identities, 4)
	for i, want := range []int64{1, 1, -1, 0} {
		assert.Equal(t, want, identities[i].SponsorID, "token %d", i+1)
	}
	assert.Equal(t, "Brook", identities[1].Sponsor)
	assert.Equal(t, "gone", identities[2].Sponsor)

	var settings []*UserSetting
	require.NoError(t, x.Find(&settings))
	require.Len(t, settings, 1, "only an inactive account with repositories was closed to Git before")
	assert.Equal(t, UserSetting{ID: settings[0].ID, UserID: 2, SettingKey: "git.blocked", SettingValue: "inactive"}, *settings[0])
}
