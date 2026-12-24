// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"gitea.dev/modules/json"
)

// the server can cap the page size below --limit. Keep unknown fields for --json
func (c *client) list(ctx context.Context, path, field string, limit int) (json.Value, error) {
	var envelope map[string]json.Value
	var previous json.Value
	items := []json.Value{}
	for page := 1; ; page++ {
		resp, err := c.do(ctx, http.MethodGet, path+"&page="+strconv.Itoa(page), nil, nil)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		total, _ := strconv.Atoi(resp.Header.Get("X-Total-Count"))
		if field != "" {
			var object map[string]json.Value
			if err := json.Unmarshal(data, &object); err != nil {
				return nil, err
			}
			if page == 1 {
				envelope = object
			}
			if total == 0 {
				total, _ = strconv.Atoi(string(object["total_count"]))
			}
			data = object[field]
		}
		var batch []json.Value
		if err := json.Unmarshal(data, &batch); err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		if bytes.Equal(data, previous) {
			return nil, fmt.Errorf("server repeated page %d of %s", page-1, path)
		}
		previous = data
		items = append(items, batch...)
		if limit > 0 && len(items) >= limit {
			items = items[:limit]
			break
		}
		if len(items) >= total && !strings.Contains(resp.Header.Get("Link"), `rel="next"`) {
			break
		}
	}
	raw, err := json.Marshal(items)
	if err != nil || field == "" {
		return raw, err
	}
	envelope[field] = raw
	return json.Marshal(envelope)
}
