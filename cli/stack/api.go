// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
)

type client struct {
	baseURL, token string
	repo           string // owner/name, already path-escaped
}

type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.status, e.message) }

func isStatus(err error, status int) bool {
	var e *apiError
	return errors.As(err, &e) && e.status == status
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.baseURL, "/")+"/api/v1/repos/"+c.repo+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "token "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var msg struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &msg) != nil || msg.Message == "" {
			msg.Message = strings.TrimSpace(string(data))
		}
		return &apiError{status: resp.StatusCode, message: msg.Message}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (c *client) repository(ctx context.Context) (*api.Repository, error) {
	var repo api.Repository
	return &repo, c.do(ctx, http.MethodGet, "", nil, &repo)
}

// openPulls maps head branch to open pull request, ignoring pull requests from forks
func (c *client) openPulls(ctx context.Context) (map[string]*api.PullRequest, error) {
	pulls := map[string]*api.PullRequest{}
	for page := 1; ; page++ {
		var batch []*api.PullRequest
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/pulls?state=open&limit=50&page=%d", page), nil, &batch); err != nil {
			return nil, err
		}
		for _, pr := range batch {
			if pr.Head != nil && pr.Base != nil && pr.Head.RepoID == pr.Base.RepoID {
				pulls[pr.Head.Ref] = pr
			}
		}
		if len(batch) < 50 {
			return pulls, nil
		}
	}
}

func (c *client) pullByBaseHead(ctx context.Context, base, head string) (*api.PullRequest, error) {
	var pr api.PullRequest
	err := c.do(ctx, http.MethodGet, "/pulls/"+url.PathEscape(base)+"/"+url.PathEscape(head), nil, &pr)
	if isStatus(err, http.StatusNotFound) {
		return nil, errNoPull
	} else if err != nil {
		return nil, err
	}
	if pr.Head == nil || pr.Base == nil || pr.Head.RepoID != pr.Base.RepoID {
		return nil, errNoPull
	}
	return &pr, nil
}

func (c *client) pull(ctx context.Context, index int64) (*api.PullRequest, error) {
	var pr api.PullRequest
	return &pr, c.do(ctx, http.MethodGet, fmt.Sprintf("/pulls/%d", index), nil, &pr)
}

func (c *client) createPull(ctx context.Context, head, base, title, body string) (*api.PullRequest, error) {
	var pr api.PullRequest
	return &pr, c.do(ctx, http.MethodPost, "/pulls", api.CreatePullRequestOption{Head: head, Base: base, Title: title, Body: body}, &pr)
}

func (c *client) retarget(ctx context.Context, index int64, base string) error {
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/pulls/%d", index), api.EditPullRequestOption{Base: base}, nil)
}

func (c *client) stack(ctx context.Context, index int64) (*api.PullRequestStack, error) {
	var stack api.PullRequestStack
	return &stack, c.do(ctx, http.MethodGet, fmt.Sprintf("/pulls/%d/stack?limit=50", index), nil, &stack)
}

func (c *client) merge(ctx context.Context, index int64, style, headSHA, expectedBase string) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/pulls/%d/merge", index), struct {
		Do           string `json:"do"`
		HeadCommitID string `json:"head_commit_id"`
		ExpectedBase string `json:"expected_base"`
	}{style, headSHA, expectedBase}, nil)
}
