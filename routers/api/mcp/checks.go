// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	git_model "gitea.dev/models/git"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	jobLogLines      = 50
	jobLogBytes      = 8 * 1024
	totalJobLogBytes = 32 * 1024
)

type failedJob struct {
	JobID    int64  `json:"job_id"`
	Name     string `json:"name"`
	LogTail  string `json:"log_tail,omitempty"`
	LogError string `json:"log_error,omitempty"`
}

type combinedChecks struct {
	api.CombinedStatus
	FailedJobs []failedJob `json:"failed_jobs,omitempty"`
}

type pullReadiness struct {
	api.PullRequestReadiness
	FailedJobs []failedJob `json:"failed_jobs,omitempty"`
}

type checkStatusesKey struct{}

func addCheckTools(s *mcp.Server, c *client) {
	mcp.AddTool(s, &mcp.Tool{Name: "get_checks", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Get commit checks with target URLs and failed Actions job log tails, by the head SHA from readiness."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		SHA string `json:"sha"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		if len(a.SHA) != 40 && len(a.SHA) != 64 {
			return result("", errors.New("sha must be a full commit hash"))
		}
		for _, ch := range a.SHA {
			if !strings.ContainsRune("0123456789abcdefABCDEF", ch) {
				return result("", errors.New("invalid sha"))
			}
		}
		var checks combinedChecks
		checks.FailedJobs, err = c.checkDiagnostics(ctx, path, path+"/commits/"+a.SHA+"/status", &checks.CombinedStatus)
		if err != nil {
			return result("", err)
		}
		text, err := json.Marshal(checks)
		return result(string(text), err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "get_job_logs", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Get an Actions job's plain text logs."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		JobID int64 `json:"job_id"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		if a.JobID <= 0 {
			return result("", errors.New("job_id must be positive"))
		}
		text, _, err := c.jobLogs(ctx, path, a.JobID, 0)
		return result(text, err)
	})
}

// CheckStatuses receives the original statuses during an MCP dispatch, before JSON loses the Actions creator ID.
func CheckStatuses(ctx context.Context) *[]*git_model.CommitStatus {
	statuses, _ := ctx.Value(checkStatusesKey{}).(*[]*git_model.CommitStatus)
	return statuses
}

func (c *client) checkDiagnostics(ctx context.Context, repoPath, statusPath string, target any) ([]failedJob, error) {
	r, err := newRequest(ctx, http.MethodGet, statusPath, nil)
	if err != nil {
		return nil, err
	}
	var statuses []*git_model.CommitStatus
	r = r.WithContext(context.WithValue(r.Context(), checkStatusesKey{}, &statuses))
	text, err := c.dispatch(r).text()
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(text), target); err != nil {
		return nil, err
	}

	var failures []failedJob
	seen := make(map[int64]bool)
	remaining := totalJobLogBytes
	for _, status := range statuses {
		if status.CreatorID != user_model.ActionsUserID || !status.State.IsFailure() {
			continue
		}
		runID, jobID, ok := status.ParseGiteaActionsTargetURL(ctx)
		if !ok || seen[jobID] {
			continue
		}
		seen[jobID] = true
		jobPath := fmt.Sprintf("%s/actions/jobs/%d", repoPath, jobID)
		text, err := c.json(ctx, http.MethodGet, jobPath, nil)
		if err != nil {
			continue
		}
		var job api.ActionWorkflowJob
		// Commit statuses also report cancellations as failures.
		if err := json.Unmarshal([]byte(text), &job); err != nil || job.RunID != runID || job.Conclusion != "failure" {
			continue
		}

		failure := failedJob{JobID: job.ID, Name: job.Name}
		if remaining == 0 {
			failure.LogError = "log tail budget exhausted"
		} else {
			tail, truncated, err := c.jobLogs(ctx, repoPath, jobID, min(jobLogBytes, remaining))
			switch {
			case err != nil:
				failure.LogError = "log expired or unreadable"
			case tail == "":
				failure.LogError = "log is empty"
			default:
				failure.LogTail = lastLogLines(tail, truncated)
				remaining -= len(failure.LogTail)
			}
		}
		failures = append(failures, failure)
	}
	return failures, nil
}

func (c *client) jobLogs(ctx context.Context, repoPath string, jobID int64, limit int) (text string, truncated bool, err error) {
	r, err := newRequest(ctx, http.MethodGet, fmt.Sprintf("%s/actions/jobs/%d/logs", repoPath, jobID), nil)
	if err != nil {
		return "", false, err
	}
	if limit > 0 {
		r.Header.Set("Range", "bytes=-"+strconv.Itoa(limit))
	}
	w := c.dispatch(r)
	text, err = w.text()
	if err != nil || limit == 0 {
		return text, false, err
	}
	if length, err := strconv.Atoi(w.header.Get("Content-Length")); err != nil || len(text) != length || length > limit {
		return "", false, errors.New("incomplete job log")
	}
	return text, w.code == http.StatusPartialContent && !strings.HasPrefix(w.header.Get("Content-Range"), "bytes 0-"), nil
}

func lastLogLines(tail string, truncated bool) string {
	beforeLast := strings.TrimSuffix(tail, "\n")
	if truncated {
		// Drop the first partial line, unless it is all we have.
		if i := strings.IndexByte(beforeLast, '\n'); i >= 0 {
			tail, beforeLast = tail[i+1:], beforeLast[i+1:]
		}
	}
	for range jobLogLines {
		i := strings.LastIndexByte(beforeLast, '\n')
		if i < 0 {
			return strings.ToValidUTF8(tail, "")
		}
		beforeLast = beforeLast[:i]
	}
	return strings.ToValidUTF8(tail[len(beforeLast)+1:], "")
}
