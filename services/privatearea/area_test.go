// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	branchroom_service "gitea.dev/services/branchroom"
	repo_service "gitea.dev/services/repository"

	_ "gitea.dev/models/activities"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	unittest.MainTest(m)
}

func TestPrivateArea(t *testing.T) {
	unittest.PrepareTestEnv(t)
	defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, true)()
	ctx := t.Context()

	// org3/repo3 is private, user2 owns the organisation, user4 is in a team with write access to it
	parent := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	orgOwner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	member := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	stranger := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	siteAdmin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})

	area, err := Create(ctx, parent, orgOwner, CreateOptions{Name: "embargo", People: []*user_model.User{member}, Role: branchroom_model.AreaRoleWrite})
	require.NoError(t, err)
	hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})

	// the page check and the SQL filter behind lists, search and feeds have to agree
	accessOf := func(user *user_model.User) perm_model.AccessMode {
		t.Helper()
		permission, err := access_model.GetIndividualUserRepoPermission(ctx, hidden, user)
		require.NoError(t, err)
		if user == nil || !user.IsAdmin {
			listed, err := db.GetEngine(ctx).Where(repo_model.AccessibleRepositoryCondition(user, unit.TypeInvalid)).ID(hidden.ID).Exist(new(repo_model.Repository))
			require.NoError(t, err)
			assert.Equal(t, permission.CanRead(unit.TypeCode), listed)
		}
		return permission.UnitAccessMode(unit.TypeCode)
	}
	assert.Equal(t, perm_model.AccessModeNone, accessOf(nil))
	assert.Equal(t, perm_model.AccessModeNone, accessOf(stranger))
	assert.Equal(t, perm_model.AccessModeNone, accessOf(orgOwner), "owning the organisation is not enough")
	assert.Equal(t, perm_model.AccessModeWrite, accessOf(member))
	assert.Equal(t, perm_model.AccessModeOwner, accessOf(siteAdmin))

	require.NoError(t, SetPerson(ctx, parent, area, siteAdmin, orgOwner, branchroom_model.AreaRoleRead, 0))
	assert.Equal(t, perm_model.AccessModeRead, accessOf(orgOwner))
	require.Error(t, SetPerson(ctx, parent, area, siteAdmin, stranger, branchroom_model.AreaRoleRead, 0), "someone who can't read the repository can't be named")

	t.Run("AccessEndsOnItsDate", func(t *testing.T) {
		require.NoError(t, SetPerson(ctx, parent, area, siteAdmin, orgOwner, branchroom_model.AreaRoleRead, timeutil.TimeStampNow().AddDuration(time.Hour)))
		assert.Equal(t, perm_model.AccessModeRead, accessOf(orgOwner))
		defer timeutil.MockSet(time.Now().Add(2 * time.Hour))()
		assert.Equal(t, perm_model.AccessModeNone, accessOf(orgOwner))
		require.NoError(t, SyncAllPeople(ctx))
		unittest.AssertNotExistsBean(t, &repo_model.Collaboration{RepoID: hidden.ID, UserID: orgOwner.ID})
	})
	t.Run("AccessEndsWithTheRepository", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, false)()
		assert.Equal(t, perm_model.AccessModeNone, accessOf(member))
	})
	t.Run("OnlyRunnersOfTheHolder", func(t *testing.T) {
		job := &actions_model.ActionRunJob{RepoID: hidden.ID, OwnerID: hidden.OwnerID, RunID: 1, Status: actions_model.StatusWaiting}
		require.NoError(t, db.Insert(ctx, job))
		defer func() { _, _ = db.DeleteByID[actions_model.ActionRunJob](ctx, job.ID) }()
		for ownerID, sees := range map[int64]bool{0: false, orgOwner.ID: false, hidden.OwnerID: true} {
			cond, err := actions_model.PrivateAreaRunnerCond(ctx, &actions_model.ActionRunner{OwnerID: ownerID})
			require.NoError(t, err)
			found, err := db.GetEngine(ctx).Where(cond).ID(job.ID).Exist(new(actions_model.ActionRunJob))
			require.NoError(t, err)
			assert.Equal(t, sees, found, ownerID)
		}
	})

	require.NoError(t, RemovePerson(ctx, area, siteAdmin, orgOwner.ID))
	t.Run("CommitsStayPrivate", func(t *testing.T) {
		base, _, err := gitcmd.NewCommand("rev-parse").AddDynamicArguments("refs/heads/" + parent.DefaultBranch).WithRepo(hidden).RunStdString(ctx)
		require.NoError(t, err, "the public base has to be there")
		base = base[:40]
		commit := func(message string) string {
			out, _, err := gitcmd.NewCommand("commit-tree", "-p").AddDynamicArguments(base).AddOptionValues("-m", message).AddDynamicArguments(base+"^{tree}").AddConfig("user.name", "a").AddConfig("user.email", "a@example.com").WithRepo(hidden).RunStdString(ctx)
			require.NoError(t, err)
			return out[:40]
		}
		secret, wasPublic := commit("secret"), commit("was public")
		require.NoError(t, git.UpdateRef(ctx, hidden, "refs/heads/private/fix", secret))
		require.NoError(t, git.FetchRemoteCommitUpdateRef(ctx, parent, hidden, wasPublic, "refs/heads/moved"))
		require.NoError(t, SyncPublic(ctx, parent, area))
		require.NoError(t, git.RemoveRef(ctx, parent, "refs/heads/moved"))
		require.NoError(t, SyncPublic(ctx, parent, area))
		require.NoError(t, git.FetchRemoteTempCommit(ctx, parent, hidden, secret))

		push := func(doer *user_model.User, commitID string) error {
			return branchroom_service.CheckPrivatePush(ctx, doer, parent, "refs/heads/other", commitID, nil)
		}
		require.NoError(t, push(orgOwner, wasPublic), "a commit that was public once stays pushable")
		require.ErrorContains(t, push(member, secret), "embargo")
		require.Error(t, push(orgOwner, secret))
		assert.NotContains(t, push(orgOwner, secret).Error(), "private", "someone without access must not learn why")
		require.Error(t, push(siteAdmin, secret))
	})

	t.Run("FollowsTheDefaultBranch", func(t *testing.T) {
		first := parent.DefaultBranch
		require.NoError(t, git.UpdateRef(ctx, parent, "refs/heads/next", "refs/heads/"+first))
		for _, name := range []string{"next", first} {
			parent.DefaultBranch = name
			require.NoError(t, SyncPublic(ctx, parent, area))
			assert.Equal(t, name, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: hidden.ID}).DefaultBranch)
		}
	})

	require.Error(t, RemovePerson(ctx, area, siteAdmin, member.ID), "the last person can't be removed")

	require.NoError(t, repo_service.DeleteRepositoryDirectly(ctx, parent.ID))
	unittest.AssertNotExistsBean(t, &repo_model.Repository{ID: hidden.ID})
	unittest.AssertNotExistsBean(t, &branchroom_model.Area{ID: area.ID})
}

func TestDeleteWithStaleAreaMapping(t *testing.T) {
	unittest.PrepareTestEnv(t)
	defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, true)()
	ctx := t.Context()
	parent := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	area, err := Create(ctx, parent, owner, CreateOptions{Name: "first", People: []*user_model.User{owner}, Role: branchroom_model.AreaRoleRead})
	require.NoError(t, err)
	// the restored ID of a second area now belongs to an ordinary repository
	scope := &branchroom_model.Scope{Kind: branchroom_model.ScopeKindRepository, RepoID: 1, Name: "second", State: branchroom_model.ScopeStateActive, OwnerType: branchroom_model.ScopeOwnerTypeUser, OwnerID: owner.ID, CreatedByID: owner.ID}
	require.NoError(t, branchroom_model.InsertScope(ctx, scope))
	require.NoError(t, db.Insert(ctx, &branchroom_model.Area{RepoID: parent.ID, ScopeID: scope.ID, HiddenRepoID: 1, Name: "second"}))
	require.Error(t, repo_service.DeleteRepositoryDirectly(ctx, parent.ID))
	for _, id := range []int64{parent.ID, area.HiddenRepoID, 1} {
		unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
	}
}
