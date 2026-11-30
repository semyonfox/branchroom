// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
)

func TestRateLimiter(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	l := NewRateLimiter(2, time.Hour)
	l.now = func() time.Time { return now }
	check := func(req *http.Request, doer *user_model.User, addr string) (bool, http.Header) {
		w := httptest.NewRecorder()
		return l.Check(w, req, doer, addr), w.Header()
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/user", nil)
	agent := &user_model.User{ID: 1, ExtDoerData: user_model.NewAccessTokenExtDoerData(&auth_model.AccessToken{ID: 7})}
	session := &user_model.User{ID: 1}

	ok, h := check(req, agent, "")
	assert.True(t, ok)
	assert.Equal(t, "1", h.Get("X-RateLimit-Remaining"))
	ok, _ = check(req, agent, "")
	assert.True(t, ok)
	ok, h = check(req, agent, "")
	assert.False(t, ok)
	assert.Equal(t, "3600", h.Get("Retry-After"))

	ok, _ = check(req, session, "") // a token has its own budget, separate from its owner's session
	assert.True(t, ok)
	ok, _ = check(req.WithContext(WithoutRateLimit(req.Context())), agent, "")
	assert.True(t, ok)
	ok, _ = check(req, user_model.NewActionsUserWithTaskID(3), "")
	assert.True(t, ok)

	ok, _ = check(req, nil, "192.0.2.1:1000")
	assert.True(t, ok)
	ok, _ = check(req, nil, "192.0.2.1:2000")
	assert.True(t, ok)
	ok, _ = check(req, nil, "192.0.2.1:3000") // anonymous callers are counted per IP, not per connection
	assert.False(t, ok)

	now = now.Add(time.Hour)
	ok, _ = check(req, agent, "")
	assert.True(t, ok)
}
