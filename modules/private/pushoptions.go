// Copyright 2024 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"fmt"
	"strconv"
	"strings"

	"gitea.dev/modules/optional"
)

const PullRequestPushOptionPrefix = "merge_request."

type PullRequestPushOptions struct {
	Create, Draft, AutoMerge, RemoveSourceBranch bool
	Target                                       string
	Title, Description                           *string
	Labels                                       []string
}

func ParsePullRequestPushOptions(lines []string) (opts PullRequestPushOptions, warnings []string) {
	invalidTargetOrDraft := false
	for _, line := range lines {
		key, value, hasValue := strings.Cut(line, "=")
		var flag *bool
		switch key {
		case "merge_request.create":
			flag = &opts.Create
		case "merge_request.draft":
			flag = &opts.Draft
		case "merge_request.auto_merge", "merge_request.merge_when_pipeline_succeeds":
			flag = &opts.AutoMerge
		case "merge_request.remove_source_branch":
			flag = &opts.RemoveSourceBranch
		case "merge_request.target", "merge_request.title", "merge_request.description", "merge_request.label":
			if !hasValue || (key != "merge_request.description" && strings.TrimSpace(value) == "") {
				warnings = append(warnings, key+" requires a value")
				invalidTargetOrDraft = invalidTargetOrDraft || key == "merge_request.target"
				continue
			}
			switch key {
			case "merge_request.target":
				opts.Target = value
			case "merge_request.title":
				opts.Title = new(strings.TrimSpace(value))
			case "merge_request.description":
				opts.Description = &value
			case "merge_request.label":
				opts.Labels = append(opts.Labels, value)
			}
		default:
			warnings = append(warnings, fmt.Sprintf("unsupported push option %q", key))
		}
		if flag != nil {
			if hasValue {
				warnings = append(warnings, key+" takes no value")
				invalidTargetOrDraft = invalidTargetOrDraft || key == "merge_request.draft"
				continue
			}
			*flag = true
		}
	}
	if invalidTargetOrDraft {
		return PullRequestPushOptions{}, append(warnings, "Skipped pull request options because the target or draft option was invalid.")
	}
	return opts, warnings
}

// GitPushOptions is a wrapper around a map[string]string
type GitPushOptions map[string]string

// GitPushOptions keys
const (
	GitPushOptionRepoPrivate  = "repo.private"
	GitPushOptionRepoTemplate = "repo.template"
	GitPushOptionForcePush    = "force-push"
	GitPushOptionAllowSecrets = "secret_scanning.allow"
)

// Bool checks for a key in the map and parses as a boolean
// An option without value is considered true, eg: "-o force-push" or "-o repo.private"
func (g GitPushOptions) Bool(key string) optional.Option[bool] {
	if val, ok := g[key]; ok {
		if val == "" {
			return optional.Some(true)
		}
		if b, err := strconv.ParseBool(val); err == nil {
			return optional.Some(b)
		}
	}
	return optional.None[bool]()
}

// AddFromKeyValue adds a key value pair to the map by "key=value" format or "key" for empty value
func (g GitPushOptions) AddFromKeyValue(line string) {
	kv := strings.SplitN(line, "=", 2)
	if len(kv) == 2 {
		g[kv[0]] = kv[1]
	} else {
		g[kv[0]] = ""
	}
}
