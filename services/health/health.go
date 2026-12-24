// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package health tells a site administrator which part of the site needs attention and what to do about it.
package health

import (
	"context"
	"fmt"
	"html/template"
	"time"

	"gitea.dev/modules/log"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/translation"

	"golang.org/x/sync/singleflight"
)

type State string

const (
	OK      State = "ok"
	Off     State = "off" // not in use, nothing to fix
	Warn    State = "warn"
	Broken  State = "broken"
	Unknown State = "unknown" // could not be checked, which is never shown as fine
)

type Row struct {
	Key   string // the name is admin.health.row.<Key>
	State State
	Fact  template.HTML
	Next  template.HTML
	Link  string // where to do the next action
}

type check struct {
	key string
	run func(ctx context.Context, locale translation.Locale) ([]Row, error)
}

const checkTimeout = 5 * time.Second

// a check stuck on a dead mount is joined by the next request instead of being started again
var running singleflight.Group

// Check runs every check at once. A failing, slow or crashing check only costs its own row
func Check(ctx context.Context, locale translation.Locale) []Row {
	return runChecks(ctx, locale, checks())
}

func runChecks(ctx context.Context, locale translation.Locale, checks []check) (rows []Row) {
	results := make([]<-chan singleflight.Result, len(checks))
	for i, c := range checks {
		results[i] = running.DoChan(c.key+"/"+locale.Language(), func() (any, error) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkTimeout)
			defer cancel()
			return runCheck(ctx, locale, c)
		})
	}
	deadline := time.After(checkTimeout + time.Second)
	expired := false
	for i, c := range checks {
		var result singleflight.Result
		if !expired {
			select {
			case result = <-results[i]:
			case <-deadline:
				expired = true
			}
		}
		if expired {
			select {
			case result = <-results[i]:
			default:
				rows = append(rows, Row{Key: c.key, State: Unknown, Fact: locale.Tr("admin.health.check_timeout")})
				continue
			}
		}
		if result.Err != nil {
			log.Error("Health check %s: %v", c.key, result.Err)
			rows = append(rows, Row{Key: c.key, State: Unknown, Fact: locale.Tr("admin.health.check_failed", result.Err.Error())})
			continue
		}
		rows = append(rows, result.Val.([]Row)...) //nolint:forcetypeassert // set by runCheck
	}
	return rows
}

func runCheck(ctx context.Context, locale translation.Locale, c check) (rows []Row, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
			log.Error("Health check %s: %v\n%s", c.key, r, log.Stack(2))
		}
	}()
	return c.run(ctx, locale)
}

func timeSince(t any) template.HTML {
	return templates.TimeSince(t)
}
