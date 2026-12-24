// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"
)

const (
	// the server's built-in public app for command-line clients, models/auth/oauth2.go
	oauthClientID = "d57cb8c4-630c-4168-8324-ec79935e18d4"
	// never leave this empty, the server reads that as every scope
	oauthScope = "read:user write:issue write:repository"
)

// a variable so tests don't wait out real polling intervals
var pollUnit = time.Second

// errNoDeviceFlow means the server cannot sign in this way, a pasted token still works
var errNoDeviceFlow = errors.New("this server does not offer browser sign-in for command-line clients")

type oauthError struct {
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

func (e *oauthError) Error() string { return cmp.Or(e.Description, e.Code) }

type oauthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

func (t *oauthToken) apply(h *host) {
	h.Token, h.Expires = t.AccessToken, time.Now().Add(time.Duration(t.ExpiresIn)*time.Second).Unix()
	h.Refresh = cmp.Or(t.RefreshToken, h.Refresh)
}

func oauthPost(ctx context.Context, serverURL, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+"/login/oauth/"+path, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("oauthPost: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", name+"/"+version)
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach %s: %w. Check the URL and your network", serverURL, errors.Unwrap(err))
	}
	defer resp.Body.Close()
	data, err := readAllLimited(resp.Body, 16*1024*1024)
	if err != nil {
		return fmt.Errorf("oauthPost: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests {
			return errors.New(rateLimitMessage(resp))
		}
		if resp.StatusCode >= 500 {
			return fmt.Errorf("%s answered the sign-in with HTTP %d", serverURL, resp.StatusCode)
		}
		e := &oauthError{}
		if json.Unmarshal(data, e) == nil && e.Code != "" {
			return e
		}
		if resp.StatusCode == http.StatusNotFound {
			return errNoDeviceFlow
		}
		return fmt.Errorf("%s answered the sign-in with HTTP %d", serverURL, resp.StatusCode)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s sent an unexpected sign-in answer: %w", serverURL, err)
	}
	return nil
}

// deviceLogin asks for a code, shows it and waits until someone approves it in any browser
func deviceLogin(ctx context.Context, serverURL string) (*oauthToken, error) {
	var auth struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		CompleteURI     string `json:"verification_uri_complete"`
		ExpiresIn       int64  `json:"expires_in"`
		Interval        int64  `json:"interval"`
	}
	err := oauthPost(ctx, serverURL, "device_authorization", url.Values{"client_id": {oauthClientID}, "scope": {oauthScope}}, &auth)
	if e, ok := errors.AsType[*oauthError](err); ok && (e.Code == "invalid_client" || e.Code == "unauthorized_client") {
		return nil, errNoDeviceFlow
	} else if err != nil {
		return nil, err
	}
	terminal.Statusf("Open %s in a browser on any device and check that it shows the code %s\n", cmp.Or(auth.CompleteURI, auth.VerificationURI), auth.UserCode)
	fmt.Fprintln(os.Stderr, "Waiting for you to approve it. Press Ctrl+C to stop")

	interval := time.Duration(max(auth.Interval, 1)) * pollUnit
	deadline := time.Now().Add(time.Duration(auth.ExpiresIn) * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		token := &oauthToken{}
		err := oauthPost(ctx, serverURL, "access_token", url.Values{
			"client_id":   {oauthClientID},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {auth.DeviceCode},
		}, token)
		if err == nil {
			return token, nil
		}
		e, ok := errors.AsType[*oauthError](err)
		if !ok {
			return nil, err
		}
		switch e.Code {
		case "authorization_pending":
		case "slow_down":
			interval += 5 * pollUnit
		case "access_denied":
			return nil, &exitError{code: exitAuth, err: errors.New("the sign-in was refused in the browser")}
		case "expired_token":
			deadline = time.Time{}
		default:
			return nil, &exitError{code: exitAuth, err: e}
		}
	}
	return nil, &exitError{code: exitAuth, err: fmt.Errorf("the code expired before anyone approved it. Run `%s auth login --host %s` again", name, serverURL)}
}

// fresh returns the host with a usable token. The refresh runs under the config lock and
// rereads the file, because using a refresh token twice can end the whole sign-in.
func fresh(ctx context.Context, h *host) (*host, error) {
	valid := func(h *host) bool {
		return h.Refresh == "" || time.Until(time.Unix(h.Expires, 0)) > time.Minute
	}
	if h.fromEnv || valid(h) {
		return h, nil
	}
	serverURL := h.URL
	err := updateConfig(ctx, func(cfg *config) error {
		if h = cfg.find(serverURL); h == nil {
			return notLoggedIn(serverURL)
		} else if valid(h) {
			return nil
		}
		token := &oauthToken{}
		err := oauthPost(ctx, serverURL, "access_token", url.Values{
			"client_id": {oauthClientID}, "grant_type": {"refresh_token"}, "refresh_token": {h.Refresh},
		}, token)
		if e, ok := errors.AsType[*oauthError](err); ok && e.Code != "server_error" {
			return &exitError{code: exitAuth, err: fmt.Errorf("your sign-in to %s has ended. Run `%s auth login --host %s` to sign in again", serverURL, name, serverURL)}
		} else if err != nil {
			return err
		}
		token.apply(h)
		return nil
	})
	return h, err
}
