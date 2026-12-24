// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"
)

const (
	exitOK         = 0
	exitError1     = 1
	exitUsage      = 2
	exitAuth       = 3
	exitPermission = 4
	exitNotFound   = 5
	exitBlocked    = 6
)

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func usageErrorf(format string, args ...any) error {
	return &exitError{code: exitUsage, err: fmt.Errorf(format, args...)}
}

func blockedErrorf(format string, args ...any) error {
	return &exitError{code: exitBlocked, err: fmt.Errorf(format, args...)}
}

func notLoggedIn(serverURL string) error {
	if serverURL == "" {
		return &exitError{code: exitAuth, err: fmt.Errorf("not signed in. Run `%s auth login --host URL`, with --with-token to use an access token, or set %s and %s", name, envHost, envToken)}
	}
	return &exitError{code: exitAuth, err: fmt.Errorf("not signed in to %s. Run `%s auth login --host %s`, or set %s", serverURL, name, serverURL, envToken)}
}

// apiError is a non-2xx response
type apiError struct {
	Status  int
	Message string
	Body    []byte
	host    *host
	what    string
}

func (e *apiError) Error() string {
	msg := e.Message
	switch e.Status {
	case http.StatusUnauthorized:
		if e.host.fromEnv {
			return fmt.Sprintf("%s rejected the token in %s (%s). Check that it is current", e.host.URL, envToken, msg)
		}
		return fmt.Sprintf("%s rejected your token (%s). Run `%s auth login --host %s` to sign in again", e.host.URL, msg, name, e.host.URL)
	case http.StatusForbidden:
		return fmt.Sprintf("permission denied for %s: %s. Ask an owner of the repository for access, or use a token with the needed scopes", e.what, msg)
	case http.StatusNotFound:
		return e.what + " not found, or you cannot see it. Check the name and that you are signed in as the right user"
	}
	return fmt.Sprintf("%s: %s (HTTP %d)", e.what, msg, e.Status)
}

// HTTPStatus lets the stack package tell failures apart
func (e *apiError) HTTPStatus() int { return e.Status }

func (e *apiError) exitCode() int {
	switch e.Status {
	case http.StatusUnauthorized:
		return exitAuth
	case http.StatusForbidden:
		return exitPermission
	case http.StatusNotFound:
		return exitNotFound
	case http.StatusMethodNotAllowed:
		if e.Message == "User not allowed to merge PR" {
			return exitPermission
		}
		return exitBlocked
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return exitBlocked
	}
	return exitError1
}

type client struct {
	host *host
	http *http.Client
}

func (c *client) apiURL(path string) string {
	if strings.HasPrefix(path, "/api/") {
		return c.host.URL + path
	}
	return c.host.URL + "/api/v1" + path
}

// do sends a request and returns the response when it is 2xx, the caller closes the body
func (c *client) do(ctx context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	target := path
	if !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
		target = c.apiURL(path)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("do: %w", err)
	}
	maps.Copy(req.Header, header)
	if req.Header.Get("Content-Type") == "" && body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("User-Agent", name+"/"+version)
	// only send the token to its own server, never to a redirect or download host elsewhere
	if sameServer(target, c.host.URL) && c.host.Token != "" {
		req.Header.Set("Authorization", "token "+c.host.Token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w. Check the URL and your network", c.host.URL, errors.Unwrap(err))
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var payload struct {
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &payload) == nil && payload.Message != "" {
		msg = payload.Message
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		msg = rateLimitMessage(resp)
	}
	return resp, &apiError{Status: resp.StatusCode, Message: cmp.Or(msg, resp.Status), Body: data, host: c.host, what: method + " " + path}
}

func rateLimitMessage(resp *http.Response) string {
	if delay, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 64); err == nil {
		return fmt.Sprintf("rate limit reached. Try again in %d seconds", delay)
	}
	if when, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil {
		return "rate limit reached. Try again after " + when.Format(time.RFC3339)
	}
	return "rate limit reached. Try again later"
}

// absolute resolves the root-relative links the server sends, like /owner/repo/actions/runs/2
func (c *client) absolute(link string) string {
	base, err := url.Parse(c.host.URL)
	if err != nil || !strings.HasPrefix(link, "/") {
		return link
	}
	return base.Scheme + "://" + base.Host + link
}

func sameServer(target, serverURL string) bool {
	t, err1 := url.Parse(target)
	s, err2 := url.Parse(serverURL)
	return err1 == nil && err2 == nil && t.Scheme == s.Scheme && strings.EqualFold(t.Host, s.Host)
}

func (c *client) send(ctx context.Context, method, path string, in, out any) error {
	_, err := c.Request(ctx, method, path, in, out)
	return err
}

// Request sends in as JSON, decodes the answer into out and returns the status
func (c *client) Request(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return 0, fmt.Errorf("Request: %w", err)
		}
		body = bytes.NewReader(data)
	}
	resp, err := c.do(ctx, method, path, body, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, nil
	}
	if raw, ok := out.(*json.Value); ok {
		data, err := io.ReadAll(resp.Body)
		*raw = data
		return resp.StatusCode, err
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return 0, fmt.Errorf("unexpected response from %s %s: %w", method, path, err)
	}
	return resp.StatusCode, nil
}

func jsonBody(v any) io.Reader {
	data, _ := json.Marshal(v) // only maps of plain values reach here
	return bytes.NewReader(data)
}

func readAllLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("input too long (maximum %d bytes)", limit)
	}
	return data, err
}

func (c *client) get(ctx context.Context, path string, out any) error {
	return c.send(ctx, http.MethodGet, path, nil, out)
}

// what names a repository resource in errors, e.g. "pull request owner/repo#3"
func (e *apiError) about(what string) *apiError {
	e.what = what
	return e
}

// describe rewrites an API error to name the resource it was about
func describe(err error, what string) error {
	if e, ok := errors.AsType[*apiError](err); ok {
		return e.about(what)
	}
	return err
}

func newHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 60 * time.Second}}
}

func printJSON(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeJSON(data)
}

func printRawJSON(raw json.Value) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		return fmt.Errorf("invalid JSON from server: %w", err)
	}
	return writeJSON(buf.Bytes())
}

func writeJSON(data []byte) error {
	if bytes.IndexFunc(data, terminal.Control) >= 0 {
		var buf bytes.Buffer
		for _, r := range string(data) {
			if terminal.Control(r) {
				fmt.Fprintf(&buf, "\\u%04x", r)
			} else {
				buf.WriteRune(r)
			}
		}
		data = buf.Bytes()
	}
	_, err := os.Stdout.Write(append(data, '\n'))
	return err
}
