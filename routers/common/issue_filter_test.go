// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchIssuesRepoIDs(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	// teams 8 and 9 grant units the way current teams do, not through the legacy team-wide mode
	_, err := db.GetEngine(t.Context()).In("id", 8, 9).Cols("authorize").Update(&organization.Team{AccessMode: perm.AccessModeNone})
	require.NoError(t, err)
	publicOnlyUser2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	publicOnlyUser2.ExtDoerData = user_model.NewTokenExtDoerData(user_model.CredentialAccessToken, 1, "public-only,read:issue")

	// the indexer's is_public covers repo 1 (public under a public owner) but misses repo 38 (public
	// under a limited org) and repo 40 (public under a private org)
	cases := []struct {
		name      string
		doerID    int64
		opts      SearchIssuesRepoIDsOptions
		allPublic bool
		want      []int64
		exclude   []int64
		wantErr   error
	}{
		{
			name:      "site admin", // admins skip the accessible repository condition entirely
			doerID:    1,
			allPublic: true,
			want:      []int64{2, 38, 40},
		},
		{
			name:      "regular user",
			doerID:    2,
			allPublic: true,
			want:      []int64{2, 38},
		},
		{
			name:      "private org member",
			doerID:    5,
			allPublic: true,
			want:      []int64{38, 40},
		},
		{
			name:      "anonymous",
			allPublic: true,
			want:      []int64{0}, // the placeholder keeps the indexer off "every repository"
		},
		{
			name:      "public-only token",
			opts:      SearchIssuesRepoIDsOptions{Doer: publicOnlyUser2},
			allPublic: true,
			want:      []int64{0},
		},
		{
			name:   "owner filter", // turns allPublic off, so public repos must still be enumerated
			doerID: 2,
			opts:   SearchIssuesRepoIDsOptions{OwnerName: "user2"},
			want:   []int64{1, 2},
		},
		{
			name:    "team without the issues unit", // user20 only reads code in repo 24 through team 9
			doerID:  20,
			opts:    SearchIssuesRepoIDsOptions{OwnerName: "org17", IsPull: optional.Some(false)},
			exclude: []int64{24},
		},
		{
			name:   "team with only the issues unit", // user2 reads issues in repo 24 through team 8, which has no pull requests
			doerID: 2,
			opts:   SearchIssuesRepoIDsOptions{OwnerName: "org17", IsPull: optional.Some(false)},
			want:   []int64{24},
		},
		{
			name:    "both types without the issues unit",
			doerID:  20,
			opts:    SearchIssuesRepoIDsOptions{OwnerName: "org17"},
			exclude: []int64{24},
		},
		{
			name:    "team without owner",
			opts:    SearchIssuesRepoIDsOptions{TeamName: "team1"},
			wantErr: util.ErrInvalidArgument,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			if tc.doerID != 0 {
				opts.Doer = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: tc.doerID})
			}

			repoIDs, allPublic, err := SearchIssuesRepoIDs(t.Context(), opts)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.allPublic, allPublic)
			assert.Subset(t, repoIDs, tc.want)
			for _, id := range tc.exclude {
				assert.NotContains(t, repoIDs, id)
			}
			if allPublic {
				assert.NotContains(t, repoIDs, int64(1), "already matched by the indexer's is_public")
			}
		})
	}
}
