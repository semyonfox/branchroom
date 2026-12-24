// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	api "gitea.dev/modules/structs"
)

// API sends requests relative to /api/v1 with the caller's credentials and returns the status of a successful one.
type API interface {
	Request(ctx context.Context, method, path string, in, out any) (int, error)
}

var ErrBlocked = errors.New("blocked")

var ErrUsage = errors.New("invalid stack command")

type client struct {
	api  API
	repo string // owner/name, already path-escaped
}

func isStatus(err error, status int) bool {
	var e interface{ HTTPStatus() int }
	return errors.As(err, &e) && e.HTTPStatus() == status
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	_, err := c.api.Request(ctx, method, "/repos/"+c.repo+path, body, out)
	return err
}

func (c *client) repository(ctx context.Context) (*api.Repository, error) {
	var repo api.Repository
	return &repo, c.do(ctx, http.MethodGet, "", nil, &repo)
}

// openPulls maps head branch to open pull request, ignoring pull requests from forks
func (c *client) openPulls(ctx context.Context) (map[string]*api.PullRequest, error) {
	pulls := map[string]*api.PullRequest{}
	var first int64
	for page := 1; ; page++ {
		var batch []*api.PullRequest
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/pulls?state=open&limit=50&page=%d", page), nil, &batch); err != nil {
			return nil, err
		}
		if len(batch) == 0 { // a short page proves nothing, the server may cap pages below 50
			return pulls, nil
		}
		for i, pr := range batch {
			if pr == nil {
				return nil, errors.New("server returned a null pull request")
			}
			if i == 0 {
				if page > 1 && pr.Index == first {
					return nil, fmt.Errorf("server repeated page %d of open pull requests", page-1)
				}
				first = pr.Index
			}
			if pr.Head != nil && pr.Base != nil && pr.Head.RepoID == pr.Base.RepoID {
				pulls[pr.Head.Ref] = pr
			}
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

func (c *client) readiness(ctx context.Context, index int64) (*api.PullRequestReadiness, error) {
	var readiness api.PullRequestReadiness
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/pulls/%d/readiness", index), nil, &readiness)
	return &readiness, err
}

// merge reports whether the pull request merged now, any other success means the server only accepted the request
func (c *client) merge(ctx context.Context, index int64, style, headSHA, expectedBase string) (bool, error) {
	status, err := c.api.Request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/merge", c.repo, index), struct {
		Do           string `json:"do"`
		HeadCommitID string `json:"head_commit_id"`
		ExpectedBase string `json:"expected_base"`
	}{style, headSHA, expectedBase}, nil)
	return status == http.StatusOK, err
}
