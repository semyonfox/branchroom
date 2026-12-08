// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mergeInput struct {
	pullInput
	HeadSHA           string                `json:"head_sha" jsonschema:"Full head SHA from read_pr"`
	Style             repo_model.MergeStyle `json:"style,omitempty" jsonschema:"merge (default), rebase, squash, rebase-merge, fast-forward-only"`
	Title             string                `json:"title,omitempty"`
	Message           *string               `json:"message,omitempty"`
	WhenChecksSucceed bool                  `json:"when_checks_succeed,omitempty"`
	DeleteBranch      *bool                 `json:"delete_branch,omitempty"`
}

func (c *client) merge(ctx context.Context, _ *mcp.CallToolRequest, a mergeInput) (*mcp.CallToolResult, any, error) {
	path, err := a.path("pulls")
	if err != nil {
		return result("", err)
	}
	headSHA := strings.ToLower(a.HeadSHA)
	if !git.IsStringValidObjectID(nil, headSHA) {
		return result("", errors.New("head_sha must be a full commit hash"))
	}
	switch a.Style {
	case "":
		a.Style = repo_model.MergeStyleMerge
	case repo_model.MergeStyleMerge, repo_model.MergeStyleRebase, repo_model.MergeStyleSquash,
		repo_model.MergeStyleRebaseMerge, repo_model.MergeStyleFastForwardOnly:
	default:
		return result("", fmt.Errorf("unsupported merge style %q", a.Style))
	}

	body, err := json.Marshal(struct {
		Do                     repo_model.MergeStyle `json:"do"`
		HeadCommitID           string                `json:"head_commit_id"`
		MergeTitleField        string                `json:"merge_title_field,omitempty"`
		MergeMessageField      *string               `json:"merge_message_field,omitempty"`
		MergeWhenChecksSucceed bool                  `json:"merge_when_checks_succeed,omitempty"`
		DeleteBranchAfterMerge *bool                 `json:"delete_branch_after_merge,omitempty"`
	}{a.Style, headSHA, a.Title, a.Message, a.WhenChecksSucceed, a.DeleteBranch})
	if err != nil {
		return result("", err)
	}

	request, err := newRequest(ctx, http.MethodPost, path+"/merge", bytes.NewReader(body))
	if err != nil {
		return result("", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response := c.dispatch(request)
	if _, err := response.text(); err != nil {
		return result("", err)
	}

	var bundle struct {
		State          string                   `json:"state"`
		MergeCommitSHA string                   `json:"merge_commit_sha,omitempty"`
		Readiness      api.PullRequestReadiness `json:"readiness"`
	}
	if response.code == http.StatusCreated {
		bundle.State = "queued"
		if a.WhenChecksSucceed {
			bundle.State = "scheduled"
		}
	} else {
		bundle.State = "merged"
		text, err := c.json(ctx, http.MethodGet, path, nil)
		if err != nil {
			return result("", fmt.Errorf("PR merged. Could not read merge commit: %w", err))
		}
		var pr api.PullRequest
		if err := json.Unmarshal([]byte(text), &pr); err != nil {
			return result("", fmt.Errorf("PR merged. Could not read merge commit: %w", err))
		}
		if pr.MergedCommitID == nil || *pr.MergedCommitID == "" {
			return result("", errors.New("PR merged. The REST response did not include the merge commit"))
		}
		bundle.MergeCommitSHA = *pr.MergedCommitID
	}
	text, err := c.json(ctx, http.MethodGet, path+"/readiness", nil)
	if err != nil {
		return result("", fmt.Errorf("PR %s. Could not read readiness: %w", bundle.State, err))
	}
	if err := json.Unmarshal([]byte(text), &bundle.Readiness); err != nil {
		return result("", fmt.Errorf("PR %s. Could not read readiness: %w", bundle.State, err))
	}
	data, err := json.Marshal(bundle)
	return result(string(data), err)
}
