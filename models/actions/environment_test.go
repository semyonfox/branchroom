// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvironmentValueHistory(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.SecretKey, "test installation")()
	ctx := t.Context()
	env := &ActionEnvironment{RepoID: 1, Name: "staging", Revision: 1}
	require.NoError(t, CreateEnvironment(ctx, env))
	legacy, err := secret.EncryptSecret(setting.SecretKey, "original")
	require.NoError(t, err)
	require.NoError(t, db.Insert(ctx, &ActionEnvironmentValue{EnvironmentID: env.ID, Revision: 1, Name: "FIRST", Data: legacy}))

	_, err = ChangeEnvironmentValues(ctx, env, 2, map[string]string{"FIRST": "new", "SECOND": "another"}, nil)
	require.NoError(t, err)
	old, err := EnvironmentValues(ctx, env, 1)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"FIRST": "original"}, old)
	_, err = RollbackEnvironment(ctx, env, 2, 1)
	require.NoError(t, err)
	restored, err := EnvironmentValues(ctx, env, 0)
	require.NoError(t, err)
	assert.Equal(t, old, restored)

	// a restore must not silently associate a value with the wrong name or revision
	from := unittest.AssertExistsAndLoadBean(t, &ActionEnvironmentValue{EnvironmentID: env.ID, Revision: 2, Name: "SECOND"})
	_, err = db.GetEngine(ctx).Where("environment_id = ? AND revision = ?", env.ID, 2).And("name = ?", "FIRST").
		Cols("data").Update(&ActionEnvironmentValue{Data: from.Data})
	require.NoError(t, err)
	values, err := EnvironmentValues(ctx, env, 2)
	assert.ErrorIs(t, err, ErrEnvironmentUndecryptable)
	assert.Nil(t, values)
	_, err = RollbackEnvironment(ctx, env, 2, 2)
	assert.ErrorIs(t, err, ErrEnvironmentUndecryptable)
	assert.EqualValues(t, 3, env.Revision)

	setting.SecretKey = ""
	_, err = ChangeEnvironmentValues(ctx, env, 2, map[string]string{"THIRD": "third"}, nil)
	assert.ErrorIs(t, err, util.ErrPermissionDenied)
	stored, err := GetEnvironmentByID(ctx, env.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 3, stored.Revision)
}

func TestEnvironmentAllowsRef(t *testing.T) {
	env := &ActionEnvironment{Branches: "main\n release/*\nrefs/tags/v*\n"}
	for ref, allowed := range map[string]bool{
		"refs/heads/main":         true,
		"refs/heads/release/1.0":  true,
		"refs/heads/release/1/2":  false,
		"refs/heads/feature":      false,
		"refs/tags/v1.2.0":        true,
		"refs/heads/refs/tags/v9": false, // a branch named like a tag is not that tag
		"refs/tags/main":          false, // a tag named like a branch is not that branch
		"refs/pull/3/head":        false,
	} {
		assert.Equal(t, allowed, env.AllowsRef(ref), ref)
	}
	assert.True(t, (&ActionEnvironment{}).AllowsRef("refs/pull/3/head"), "no patterns allow every ref")
}

func TestDeleteEnvironmentWithUnstartedJob(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	env := &ActionEnvironment{RepoID: 1, Name: "production", RequireApproval: true}
	require.NoError(t, CreateEnvironment(ctx, env))
	job := &ActionRunJob{RunID: 791, RepoID: 1, Status: StatusPending, Needs: []string{"build"}, WorkflowPayload: []byte("on: push\njobs:\n  deploy:\n    environment: Production\n    runs-on: x\n    steps: [{run: echo}]\n")}
	require.NoError(t, db.Insert(ctx, job))
	assert.ErrorIs(t, DeleteEnvironment(ctx, env), util.ErrInvalidArgument, "the job would run without its approval once build is done")

	_, err := db.GetEngine(ctx).ID(job.ID).Cols("status").Update(&ActionRunJob{Status: StatusCancelled})
	require.NoError(t, err)
	assert.NoError(t, DeleteEnvironment(ctx, env))
}

func TestNormalizeEnvironmentName(t *testing.T) {
	for _, c := range [][2]string{{"Production", "production"}, {" staging ", "staging"}, {"eu-west.1_a", "eu-west.1_a"}} {
		got, err := NormalizeEnvironmentName(c[0])
		assert.NoError(t, err)
		assert.Equal(t, c[1], got)
	}
	for _, name := range []string{"", "-dev", "a/b", "../x", "dev env", string(make([]byte, 65))} {
		_, err := NormalizeEnvironmentName(name)
		assert.Error(t, err, name)
	}
}
