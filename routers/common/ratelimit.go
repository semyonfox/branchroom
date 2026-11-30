// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	user_model "gitea.dev/models/user"
)

type rateLimitWindow struct {
	reset time.Time
	used  int
}

// RateLimiter gives each caller a fixed hourly request budget, like GitHub's primary rate limit
type RateLimiter struct {
	limit  int
	period time.Duration
	now    func() time.Time

	mu      sync.Mutex
	windows map[string]*rateLimitWindow
}

func NewRateLimiter(limit int, period time.Duration) *RateLimiter {
	return &RateLimiter{limit: limit, period: period, now: time.Now, windows: map[string]*rateLimitWindow{}}
}

// take counts one request for key and reports whether it is within the budget
func (l *RateLimiter) take(key string) (allowed bool, remaining int, reset time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	w := l.windows[key]
	if w == nil || !now.Before(w.reset) {
		if len(l.windows) >= 100_000 {
			l.sweep(now)
		}
		w = &rateLimitWindow{reset: now.Add(l.period)}
		l.windows[key] = w
	}
	if w.used >= l.limit {
		return false, 0, w.reset
	}
	w.used++
	return true, l.limit - w.used, w.reset
}

func (l *RateLimiter) sweep(now time.Time) {
	for k, w := range l.windows {
		if !now.Before(w.reset) {
			delete(l.windows, k)
		}
	}
}

type rateLimitExemptKey struct{}

// WithoutRateLimit marks requests made inside an already counted request, such as the REST calls behind one MCP tool call
func WithoutRateLimit(ctx context.Context) context.Context {
	return context.WithValue(ctx, rateLimitExemptKey{}, true)
}

func rateLimitKey(doer *user_model.User, remoteAddr string) string {
	if doer == nil {
		if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
			remoteAddr = host
		}
		return "ip:" + remoteAddr
	}
	if credential := user_model.GetDoerCredential(doer); credential != "" {
		return credential
	}
	return "user:" + strconv.FormatInt(doer.ID, 10)
}

// Check counts the request, writes GitHub's rate limit headers and returns false once the budget is spent
func (l *RateLimiter) Check(w http.ResponseWriter, req *http.Request, doer *user_model.User, remoteAddr string) bool {
	if l == nil || req.Context().Value(rateLimitExemptKey{}) != nil {
		return true
	}
	key := rateLimitKey(doer, remoteAddr)
	if strings.HasPrefix(key, "gitea-actions:") {
		return true // job tokens live for one job and CI fan-out should not fail on API budget
	}
	allowed, remaining, reset := l.take(key)
	h := w.Header()
	h.Set("X-RateLimit-Limit", strconv.Itoa(l.limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	h.Set("X-RateLimit-Used", strconv.Itoa(l.limit-remaining))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	if allowed {
		return true
	}
	h.Set("Retry-After", strconv.Itoa(int(max(reset.Sub(l.now()).Seconds(), 1))))
	return false
}
