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

	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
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
		statusPath := fmt.Sprintf("%s/commits/%s/status?limit=%d", path, a.SHA, setting.API.MaxResponseItems)
		text, err := c.json(ctx, http.MethodGet, statusPath, nil)
		if err != nil {
			return result("", err)
		}
		if err := json.Unmarshal([]byte(text), &checks.CombinedStatus); err != nil {
			return result("", err)
		}
		checks.FailedJobs = c.failedCheckJobs(ctx, path, checks.Statuses, true)
		data, err := json.Marshal(checks)
		return result(string(data), err)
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

func (c *client) failedCheckJobs(ctx context.Context, repoPath string, statuses []*api.CommitStatus, withLogs bool) []failedJob {
	var failures []failedJob
	seen := make(map[int64]bool)
	remaining := totalJobLogBytes
	prefix := setting.AppSubURL + strings.TrimPrefix(repoPath, "/api/v1/repos") + "/actions/runs/"
	for _, status := range statuses {
		if !status.State.IsFailure() || len(status.TargetURL) < len(prefix) || !strings.EqualFold(status.TargetURL[:len(prefix)], prefix) {
			continue
		}
		run, job, ok := strings.Cut(status.TargetURL[len(prefix):], "/jobs/")
		if !ok {
			continue
		}
		runID, runErr := strconv.ParseInt(run, 10, 64)
		jobID, jobErr := strconv.ParseInt(job, 10, 64)
		if runErr != nil || jobErr != nil || runID <= 0 || jobID <= 0 || seen[jobID] {
			continue
		}
		jobPath := fmt.Sprintf("%s/actions/jobs/%d", repoPath, jobID)
		text, err := c.json(ctx, http.MethodGet, jobPath, nil)
		if err != nil {
			continue
		}
		var workflowJob api.ActionWorkflowJob
		// commit statuses also report cancellations as failures
		if err := json.Unmarshal([]byte(text), &workflowJob); err != nil || workflowJob.RunID != runID || workflowJob.Conclusion != "failure" {
			continue
		}
		seen[jobID] = true
		failure := failedJob{JobID: jobID, Name: workflowJob.Name}
		if withLogs {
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
		}
		failures = append(failures, failure)
	}
	return failures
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
