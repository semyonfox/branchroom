// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package install

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/services/contexttest"
	"gitea.dev/services/forms"

	"github.com/stretchr/testify/assert"
)

func TestRoutes(t *testing.T) {
	r := Routes()
	assert.NotNil(t, r)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	r.ServeHTTP(w, req)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), `class="page-content install"`)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/no-such", nil)
	r.ServeHTTP(w, req)
	assert.Equal(t, 404, w.Code)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/assets/img/gitea.svg", nil)
	r.ServeHTTP(w, req)
	assert.Equal(t, 200, w.Code)
}

func TestMain(m *testing.M) {
	setting.SetupGiteaTestEnv()
	os.Exit(m.Run())
}

func TestFillInstallConfig(t *testing.T) {
	defer test.MockVariableValue(&setting.SecretKey, "legacy default")()
	ctx, _ := contexttest.MockContext(t, "/")
	t.Run("WithEnv", func(t *testing.T) {
		f := &forms.InstallForm{AppName: "TestAppName"}
		cfg := fillInstallConfig(ctx, []string{
			"GITEA__OAUTH2__JWT_SECRET_URI=any",
			"GITEA__SECURITY__SECRET_KEY_URI=file:///private/server-key",
			"GITEA____APP_NAME=EnvAppName",
		}, f, true)
		assert.Equal(t, "EnvAppName", cfg.Section("").Key("APP_NAME").String())
		assert.Empty(t, cfg.Section("oauth2").Key("JWT_SECRET").String())
		assert.Equal(t, "any", cfg.Section("oauth2").Key("JWT_SECRET_URI").String())
		assert.Empty(t, cfg.Section("security").Key("SECRET_KEY").String())
		assert.Equal(t, "file:///private/server-key", cfg.Section("security").Key("SECRET_KEY_URI").String())
	})
	t.Run("NoEnv", func(t *testing.T) {
		f := &forms.InstallForm{AppName: "TestAppName"}
		cfg := fillInstallConfig(ctx, []string{}, f, true)
		assert.Equal(t, "TestAppName", cfg.Section("").Key("APP_NAME").String())
		assert.NotEmpty(t, cfg.Section("oauth2").Key("JWT_SECRET").String())
		assert.Empty(t, cfg.Section("oauth2").Key("JWT_SECRET_URI").String())
		first := cfg.Section("security").Key("SECRET_KEY").String()
		second := fillInstallConfig(ctx, nil, f, true).Section("security").Key("SECRET_KEY").String()
		assert.True(t, first != "" && second != "" && first != second, "each new database needs its own key")
	})
	t.Run("ExistingDatabase", func(t *testing.T) {
		cfg := fillInstallConfig(ctx, nil, &forms.InstallForm{}, false)
		assert.Empty(t, cfg.Section("security").Key("SECRET_KEY").String())
	})
	t.Run("JournalMode", func(t *testing.T) {
		mode := func(fresh bool) string {
			return fillInstallConfig(ctx, nil, &forms.InstallForm{}, fresh).Section("database").Key("SQLITE_JOURNAL_MODE").String()
		}
		defer test.MockVariableValue(&setting.Database.Path, t.TempDir()+"/gitea.db")()
		defer test.MockVariableValue(&setting.Database.Type, "sqlite3")()
		assert.Equal(t, "WAL", mode(true))
		assert.Empty(t, mode(false), "an existing database keeps its mode")
		setting.Database.Type = "postgres"
		assert.Empty(t, mode(true))
	})
	t.Run("CleanUp", func(t *testing.T) {
		tmpFile := t.TempDir() + "/test.ini"
		f := &forms.InstallForm{AppName: "foo\x00\r\nbar"}
		cfg := fillInstallConfig(ctx, []string{}, f, true)
		err := cfg.SaveTo(tmpFile)
		assert.NoError(t, err)
		ini, err := setting.NewConfigProviderFromFile(tmpFile)
		assert.NoError(t, err)
		assert.Equal(t, `foo   bar`, ini.Section("").Key("APP_NAME").String())
	})
}
