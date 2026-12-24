// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// the REST search ignores what it doesn't know, which hands an agent far more than it asked for
func checkWorkFilters(q url.Values) error {
	for name, values := range q {
		if len(values) != 1 {
			return fmt.Errorf("provide %s once", name)
		}
		switch name {
		case "type":
			if !slices.Contains([]string{"issues", "pulls", "questions"}, values[0]) {
				return errors.New("type must be issues, pulls or questions")
			}
		case "state":
			if !slices.Contains([]string{"open", "closed", "all"}, values[0]) {
				return errors.New("state must be open, closed or all")
			}
		case "page", "limit":
			if n, err := strconv.Atoi(values[0]); err != nil || n < 1 {
				return fmt.Errorf("%s must be a positive number", name)
			}
		case "owner", "q", "labels", "exclude_labels", "milestones", "since", "before", "checks", "review", "team", "created_by":
		case "priority":
			if slices.Contains(strings.Split(strings.ReplaceAll(values[0], " ", ""), ","), "") {
				return errors.New("priority must be a list of none, low, medium, high or urgent")
			}
		case "created", "assigned", "mentioned", "review_requested", "reviewed":
			if _, err := strconv.ParseBool(values[0]); err != nil {
				return fmt.Errorf("%s must be a boolean", name)
			}
		default:
			return fmt.Errorf("unknown search filter %q", name)
		}
	}
	return nil
}
