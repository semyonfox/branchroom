// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"encoding/base64"
	"fmt"

	api "gitea.dev/modules/structs"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func addCommitTool(s *mcp.Server, c *client) {
	mcp.AddTool(s, &mcp.Tool{Name: "commit_files", Description: "Commit text files."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		Branch    string `json:"branch,omitempty"`
		NewBranch string `json:"new_branch,omitempty"`
		Message   string `json:"message"`
		Files     []struct {
			Operation string  `json:"operation" jsonschema:"create,update,rename,delete"`
			Path      string  `json:"path"`
			Content   *string `json:"content,omitempty"`
			SHA       string  `json:"sha,omitempty"`
			FromPath  string  `json:"from_path,omitempty"`
		} `json:"files"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		opts := api.ChangeFilesOptions{FileOptions: api.FileOptions{Message: a.Message, BranchName: a.Branch, NewBranchName: a.NewBranch}}
		for _, f := range a.Files {
			op := &api.ChangeFileOperation{Operation: f.Operation, Path: f.Path, SHA: f.SHA, FromPath: f.FromPath}
			switch f.Operation {
			case "create", "update":
				if f.Content == nil {
					return result("", fmt.Errorf("%s requires content for %s", f.Operation, f.Path))
				}
				op.ContentBase64 = base64.StdEncoding.EncodeToString([]byte(*f.Content))
			case "rename", "delete":
				if f.Content != nil {
					return result("", fmt.Errorf("%s does not accept content", f.Operation))
				}
			default:
				return result("", fmt.Errorf("unknown file operation %q", f.Operation))
			}
			opts.Files = append(opts.Files, op)
		}
		text, err := c.json(ctx, "POST", path+"/contents", opts)
		return result(text, err)
	})
}
