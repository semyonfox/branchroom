// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"gitea.dev/modules/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type part struct {
	suffix string
	target any
	total  *int64
}

func (c *client) readParts(ctx context.Context, path string, page, limit int, parts ...part) error {
	if page < 0 || limit < 0 {
		return errors.New("page and limit cannot be negative")
	}
	for _, p := range parts {
		url := path + p.suffix
		if p.total != nil {
			url += fmt.Sprintf("?page=%d&limit=%d", max(1, page), limit)
		}
		text, err := c.readPage(ctx, url, p.total)
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(text), p.target); err != nil {
			return err
		}
	}
	return nil
}

func (c *client) readPage(ctx context.Context, path string, total *int64) (string, error) {
	req, err := newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return "", err
	}
	response := c.dispatch(req)
	text, err := response.text()
	if err != nil || total == nil {
		return text, err
	}
	*total, err = strconv.ParseInt(response.header.Get("X-Total-Count"), 10, 64)
	if err != nil {
		return "", errors.New("REST response missing list count")
	}
	return text, nil
}

func (c *client) listResult(ctx context.Context, path string) (*mcp.CallToolResult, any, error) {
	var total int64
	res, _, err := result(c.readPage(ctx, path, &total))
	if err == nil {
		res.Meta = mcp.Meta{"total_count": total}
	}
	return res, nil, err
}
