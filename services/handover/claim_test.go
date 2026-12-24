// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package handover

import (
	"context"
	"testing"
	"time"

	"gitea.dev/models/db"
	handover_model "gitea.dev/models/handover"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaim(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	successor := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	stranger := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	relation := func() *Relation {
		r, err := GetRelation(ctx, owner.ID)
		require.NoError(t, err)
		return r
	}
	owned := func(private bool) int {
		return unittest.GetCount(t, new(repo_model.Repository), unittest.Cond("owner_id = ? AND is_private = ?", owner.ID, private))
	}
	waited := func(d time.Duration) {
		_, err := db.GetEngine(ctx).Exec("UPDATE account_successor SET claimed_unix = claimed_unix - ? WHERE owner_id = ?", int64(d/time.Second), owner.ID)
		require.NoError(t, err)
	}
	public, private := owned(false), owned(true)
	require.Greater(t, public, 1)
	require.Positive(t, private)

	require.NoError(t, NameSuccessor(ctx, owner, successor.Name, false))
	require.ErrorIs(t, Claim(ctx, successor, relation(), "gone"), ErrChanged, "nothing can be claimed before accepting")
	require.Error(t, Accept(ctx, stranger, relation()))
	require.NoError(t, Accept(ctx, successor, relation()))
	require.Error(t, Claim(ctx, stranger, relation(), "gone"))
	require.NoError(t, Claim(ctx, successor, relation(), "gone"))
	require.ErrorIs(t, Claim(ctx, successor, relation(), "gone"), ErrChanged)

	_, _, err := Approve(ctx, admin, relation(), false)
	require.ErrorIs(t, err, ErrNotReady)
	waited(handover_model.ClaimWait)
	require.NoError(t, relation().SeeOwner(ctx))
	_, _, err = Approve(ctx, admin, relation(), false)
	require.ErrorIs(t, err, ErrNotReady, "an owner who opens pages is not gone")

	require.NoError(t, Object(ctx, relation(), "test"))
	require.ErrorIs(t, Claim(ctx, successor, relation(), "gone"), ErrChanged, "an objection blocks the next claim")
	_, err = db.GetEngine(ctx).Exec("UPDATE account_successor SET blocked_until_unix = ?", timeutil.TimeStampNow())
	require.NoError(t, err)
	require.NoError(t, Claim(ctx, successor, relation(), "gone"))
	waited(handover_model.ClaimWait)

	successor.IsAdmin = true
	_, _, err = Approve(ctx, successor, relation(), false)
	require.ErrorIs(t, err, ErrInvolved)

	// the owner objects while the first repository moves
	r := relation()
	ok, err := r.Approve(ctx, admin.ID)
	require.NoError(t, err)
	require.True(t, ok)
	checks := 0
	moved, _, err := MoveRepositories(ctx, admin, owner, successor, MoveOptions{Check: func(ctx context.Context) error {
		if checks++; checks == 2 {
			require.NoError(t, Object(ctx, relation(), "test"))
		}
		if still, err := r.IsStillApproved(ctx); err != nil || !still {
			return ErrChanged
		}
		return nil
	}})
	require.ErrorIs(t, err, ErrChanged)
	assert.LessOrEqual(t, moved, 1)
	assert.Equal(t, public-moved, owned(false))
	assert.Equal(t, private, owned(true))
}

func TestMoveRepositoriesReceiver(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	bot := &user_model.User{ID: 900, Name: "bot", IsActive: true, Type: user_model.UserTypeBot}
	inactive := &user_model.User{ID: 901, Name: "inactive"}
	for _, to := range []*user_model.User{owner, bot, inactive} {
		_, _, err := MoveRepositories(t.Context(), admin, owner, to, MoveOptions{})
		require.ErrorIs(t, err, ErrInvalidReceiver, to.Name)
	}
}
