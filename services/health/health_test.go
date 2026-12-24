// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/fsinfo"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResultRow(t *testing.T) {
	defer test.MockVariableValue(&setting.AppDataPath, t.TempDir())()
	require.NoError(t, os.Mkdir(StatusDir(), 0o700))
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		file  string
		state State
	}{
		"missing":         {"", Unknown},
		"recent success":  {`{"finished_at":"` + ago(time.Hour) + `","ok":true}`, OK},
		"old success":     {`{"finished_at":"` + ago(30*time.Hour) + `","ok":true}`, Warn},
		"recent failure":  {`{"finished_at":"` + ago(time.Hour) + `","ok":false,"message":"disk full"}`, Broken},
		"cut off":         {`{"finished_at":"`, Unknown},
		"no time":         {`{"ok":true}`, Unknown},
		"time in advance": {`{"finished_at":"` + ago(-time.Hour) + `","ok":true}`, Unknown},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(StatusDir(), "backup.json")
			if tc.file != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.file), 0o600))
				defer os.Remove(path)
			}
			row := resultRow(translation.MockLocale{}, "backup", 26*time.Hour)
			assert.Equal(t, tc.state, row.State)
			assert.Equal(t, tc.state != OK, row.Next != "", "everything that is not fine says what to do")
		})
	}
}

func TestRowsShowBrokenParts(t *testing.T) {
	now := time.Now()
	runner := func(name string, lastSeen time.Duration, ephemeral bool) *actions_model.ActionRunner {
		return &actions_model.ActionRunner{Name: name, Ephemeral: ephemeral, LastOnline: timeutil.TimeStamp(now.Add(-lastSeen).Unix())}
	}
	alive, dead, oneJob := runner("alive", 5*time.Second, false), runner("dead", 50*time.Second, false), runner("gone", time.Hour, true)
	runners := func(list ...*actions_model.ActionRunner) State {
		return runnersRow(translation.MockLocale{}, list, now).State
	}
	assert.Equal(t, Off, runners())
	assert.Equal(t, OK, runners(alive, oneJob))
	assert.Equal(t, Warn, runners(alive, dead))
	assert.Equal(t, Broken, runners(dead))

	journal := func(mode, network string) State {
		row := Row{State: OK}
		setJournalMode(translation.MockLocale{}, &row, mode, network)
		return row.State
	}
	assert.Equal(t, OK, journal("WAL", ""))
	assert.Equal(t, OK, journal("DELETE", ""))
	assert.Equal(t, Warn, journal("DELETE", "NFS"))
	assert.Equal(t, Broken, journal("WAL", "NFS"))

	disk := func(info fsinfo.Info) State { return diskRow(translation.MockLocale{}, "/data", &info).State }
	assert.Equal(t, OK, disk(fsinfo.Info{Free: 50 * 1024 * 1024 * 1024}))
	assert.Equal(t, Warn, disk(fsinfo.Info{Free: 2 * 1024 * 1024 * 1024}))
	assert.Equal(t, Broken, disk(fsinfo.Info{Free: 1024}))
	assert.Equal(t, Broken, disk(fsinfo.Info{Free: 50 * 1024 * 1024 * 1024, ReadOnly: true}))
}

func TestQueueStalled(t *testing.T) {
	w := &queueWatch{samples: map[string]queueSample{}}
	start := time.Now()
	look := func(items int, after time.Duration) bool { return w.stalled("mailer", items, start.Add(after)) }
	assert.False(t, look(5, 0))
	assert.False(t, look(5, 20*time.Second))
	assert.True(t, look(6, 30*time.Second))
	assert.False(t, look(4, 40*time.Second), "it moves again")
	assert.False(t, look(4, 20*time.Minute), "nobody looked in between, so nothing is known")
}

func TestFailingCheckKeepsTheOthers(t *testing.T) {
	rows := runChecks(t.Context(), translation.MockLocale{}, []check{
		{"test-error", func(context.Context, translation.Locale) ([]Row, error) { return nil, errors.New("no table") }},
		{"test-panic", func(context.Context, translation.Locale) ([]Row, error) { panic("oops") }},
		{"test-fine", func(context.Context, translation.Locale) ([]Row, error) {
			return []Row{{Key: "test-fine", State: OK}}, nil
		}},
	})
	require.Len(t, rows, 3)
	assert.Equal(t, []State{Unknown, Unknown, OK}, []State{rows[0].State, rows[1].State, rows[2].State})
}
