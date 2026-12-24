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
		req, err := newRequest(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		response := c.dispatch(req)
		text, err := response.text()
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(text), p.target); err != nil {
			return err
		}
		if p.total != nil {
			*p.total, err = strconv.ParseInt(response.header.Get("X-Total-Count"), 10, 64)
			if err != nil {
				return fmt.Errorf("missing count for %s", p.suffix)
			}
		}
	}
	return nil
}
