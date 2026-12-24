// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Handler creates stateless servers bound to the current request's credentials.
func Handler(rest http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
			return newServer(&client{rest: rest, authorization: r.Header.Get("Authorization"), otp: r.Header.Get("X-Gitea-OTP"), remoteAddr: r.RemoteAddr})
		}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 12 * 1024 * 1024}).ServeHTTP(w, r)
	}
}

type client struct {
	rest                           http.Handler
	authorization, otp, remoteAddr string
}

type response struct {
	header   http.Header
	code     int
	body     bytes.Buffer
	overflow bool
}

func (r *response) Header() http.Header  { return r.header }
func (r *response) WriteHeader(code int) { r.code = code }
func (r *response) Write(p []byte) (int, error) {
	if r.body.Len()+len(p) > 8*1024*1024 {
		r.overflow = true
		return 0, errors.New("MCP response limit exceeded")
	}
	return r.body.Write(p)
}

type isolatedContext struct{ context.Context }

func (isolatedContext) Value(any) any { return nil }

func newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	// each dispatch needs its own request data and cleanup lifecycle
	ctx = context.WithValue(isolatedContext{ctx}, chi.RouteCtxKey, chi.NewRouteContext())
	return http.NewRequestWithContext(ctx, method, path, body)
}

func (c *client) request(ctx context.Context, method, path, contentType string, body io.Reader) (string, error) {
	r, err := newRequest(ctx, method, path, body)
	if err != nil {
		return "", err
	}
	r.Header.Set("Content-Type", contentType)
	return c.dispatch(r).text()
}

func (c *client) dispatch(r *http.Request) *response {
	r.Header.Set("Authorization", c.authorization)
	r.Header.Set("X-Gitea-OTP", c.otp)
	r.RemoteAddr = c.remoteAddr
	w := &response{header: make(http.Header), code: http.StatusOK}
	c.rest.ServeHTTP(w, r)
	return w
}

func (r *response) text() (string, error) {
	if r.overflow {
		return "", errors.New("REST response exceeds 8 MiB, narrow the request")
	}
	if r.code < 200 || r.code >= 300 {
		return "", fmt.Errorf("REST returned %d: %s", r.code, r.body.String())
	}
	return r.body.String(), nil
}

func (c *client) json(ctx context.Context, method, path string, body any) (string, error) {
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return "", err
		}
	}
	return c.request(ctx, method, path, "application/json", bytes.NewReader(data))
}

type repository struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

func (r repository) path() (string, error) {
	for _, part := range []string{r.Owner, r.Repo} {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "/\\%?#") {
			return "", errors.New("invalid owner or repository")
		}
	}
	return "/api/v1/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Repo), nil
}

type pullInput struct {
	repository
	Index int64 `json:"index"`
}

func (p pullInput) path(kind string) (string, error) {
	base, err := p.repository.path()
	if err != nil {
		return "", err
	}
	if p.Index <= 0 {
		return "", errors.New("index must be positive")
	}
	return base + "/" + kind + "/" + strconv.FormatInt(p.Index, 10), nil
}

func result(text string, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

func newServer(c *client) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "Cearta", Version: "1.0.0"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "inbox", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Reviews, blocks, mentions."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		View string `json:"view,omitempty" jsonschema:"needs,assigned,waiting,updates,triage,yours,agents,mentions,snoozed,done"`
	},
	) (*mcp.CallToolResult, any, error) {
		text, err := c.json(ctx, "GET", "/api/v1/user/inbox?view="+url.QueryEscape(a.View), nil)
		return result(text, err)
	})

	mcp.AddTool(s, &mcp.Tool{Name: "find_work", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Issue/PR query string."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		Query string `json:"query"`
	},
	) (*mcp.CallToolResult, any, error) {
		q, err := url.ParseQuery(a.Query)
		if err != nil {
			return result("", err)
		}
		text, err := c.json(ctx, "GET", "/api/v1/repos/issues/search?"+q.Encode(), nil)
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "create_pr", Description: "Open head into base."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		Head  string `json:"head"`
		Base  string `json:"base"`
		Title string `json:"title"`
		Body  string `json:"body,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		return result(c.json(ctx, "POST", path+"/pulls", api.CreatePullRequestOption{
			Head: a.Head, Base: a.Base, Title: a.Title, Body: a.Body,
		}))
	})
	mcp.AddTool(s, &mcp.Tool{Name: "read_pr", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Readiness, reviews, threads or stack."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		Page      int  `json:"page,omitempty"`
		Limit     int  `json:"limit,omitempty"`
		StackOnly bool `json:"stack_only,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("pulls")
		if err != nil {
			return result("", err)
		}
		if a.Page < 0 || a.Limit < 0 {
			return result("", errors.New("page and limit cannot be negative"))
		}
		if a.StackOnly {
			return result(c.json(ctx, "GET", path+fmt.Sprintf("/stack?page=%d&limit=%d", a.Page, a.Limit), nil))
		}
		var bundle struct {
			Pull         api.PullRequest                   `json:"pull"`
			Readiness    pullReadiness                     `json:"readiness"`
			ReviewsTotal int64                             `json:"reviews_total"`
			Reviews      []api.PullReview                  `json:"reviews"`
			Threads      map[int64][]api.PullReviewComment `json:"threads"`
			Findings     []api.Finding                     `json:"findings,omitempty"`
		}
		if err := c.readParts(ctx, path, a.Page, a.Limit,
			part{"", &bundle.Pull, nil},
			part{"/reviews", &bundle.Reviews, &bundle.ReviewsTotal},
			part{"/readiness", &bundle.Readiness.PullRequestReadiness, nil},
		); err != nil {
			return result("", err)
		}
		repoPath, err := a.repository.path()
		if err != nil {
			return result("", err)
		}
		bundle.Readiness.FailedJobs = c.failedCheckJobs(ctx, repoPath, bundle.Readiness.Checks, false)
		bundle.Threads = make(map[int64][]api.PullReviewComment)
		for _, review := range bundle.Reviews {
			if review.CodeCommentsCount == 0 {
				continue
			}
			text, err := c.json(ctx, "GET", fmt.Sprintf("%s/reviews/%d/comments?page=1", path, review.ID), nil)
			if err != nil {
				return result("", err)
			}
			var comments []api.PullReviewComment
			if err := json.Unmarshal([]byte(text), &comments); err != nil {
				return result("", err)
			}
			bundle.Threads[review.ID] = comments
		}
		// needs read access to the code, which the rest doesn't
		if text, err := c.json(ctx, "GET", path+"/findings", nil); err == nil {
			if err := json.Unmarshal([]byte(text), &bundle.Findings); err != nil {
				return result("", err)
			}
		}
		bundle.Findings = slices.DeleteFunc(bundle.Findings, func(f api.Finding) bool { return f.State != "open" || f.OnTargetBranch })
		text, err := json.Marshal(bundle)
		return result(string(text), err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "merge", Description: "Merge or schedule."}, c.merge)
	mcp.AddTool(s, &mcp.Tool{Name: "rebase_stack", Description: "Rebase a stack after its bottom PR merged."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		HeadSHAs []string `json:"head_shas" jsonschema:"open layers, bottom first"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("pulls")
		if err != nil {
			return result("", err)
		}
		text, err := c.json(ctx, "POST", path+"/stack/rebase", api.RebasePullRequestStackOption{HeadCommitIDs: a.HeadSHAs})
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "review_threads", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Inline review comments."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		ReviewID int64 `json:"review_id"`
		Page     int   `json:"page,omitempty"`
		Limit    int   `json:"limit,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("pulls")
		if err != nil {
			return result("", err)
		}
		if a.Page < 0 || a.Limit < 0 {
			return result("", errors.New("page and limit cannot be negative"))
		}
		if a.ReviewID <= 0 {
			return result("", errors.New("review_id must be positive"))
		}
		text, err := c.json(ctx, "GET", fmt.Sprintf("%s/reviews/%d/comments?page=%d&limit=%d", path, a.ReviewID, a.Page, a.Limit), nil)
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "get_diff", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "PR diff."}, func(ctx context.Context, _ *mcp.CallToolRequest, a pullInput) (*mcp.CallToolResult, any, error) {
		path, err := a.path("pulls")
		if err != nil {
			return result("", err)
		}
		text, err := c.json(ctx, "GET", path+".diff", nil)
		return result(text, err)
	})
	addCheckTools(s, c)
	addTaskTools(s, c)
	mcp.AddTool(s, &mcp.Tool{Name: "environments", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Deploy rules and names."}, func(ctx context.Context, _ *mcp.CallToolRequest, a repository) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		text, err := c.json(ctx, "GET", path+"/environments", nil)
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "run_workflow", Description: "Dispatch and list jobs."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		Workflow string            `json:"workflow"`
		Ref      string            `json:"ref"`
		Inputs   map[string]string `json:"inputs,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		if a.Workflow == "" || strings.ContainsAny(a.Workflow, "/\\%?#") {
			return result("", errors.New("workflow must be a file name"))
		}
		text, err := c.json(ctx, "POST", path+"/actions/workflows/"+url.PathEscape(a.Workflow)+"/dispatches?return_run_details=true", api.CreateActionWorkflowDispatch{Ref: a.Ref, Inputs: a.Inputs})
		if err != nil {
			return result("", err)
		}
		var run api.RunDetails
		if err := json.Unmarshal([]byte(text), &run); err != nil {
			return result("", err)
		}
		jobs, err := c.json(ctx, "GET", fmt.Sprintf("%s/actions/runs/%d/jobs", path, run.WorkflowRunID), nil)
		return result(fmt.Sprintf("run %d %s\n%s", run.WorkflowRunID, run.HTMLURL, jobs), err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "comment", Description: "Issue/PR comment."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		Body string `json:"body"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("issues")
		if err != nil {
			return result("", err)
		}
		text, err := c.json(ctx, "POST", path+"/comments", api.CreateIssueCommentOption{Body: a.Body})
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "submit_review", Description: "APPROVED, REQUEST_CHANGES or COMMENT."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		Event    api.ReviewStateType           `json:"event"`
		Body     string                        `json:"body"`
		CommitID string                        `json:"commit_id,omitempty"`
		Comments []api.CreatePullReviewComment `json:"comments,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("pulls")
		if err != nil {
			return result("", err)
		}
		switch a.Event {
		case api.ReviewStateApproved, api.ReviewStateRequestChanges, api.ReviewStateComment:
		default: // REST saves any other event as a pending draft
			return result("", fmt.Errorf("event %q is not APPROVED, REQUEST_CHANGES or COMMENT", a.Event))
		}
		text, err := c.json(ctx, "POST", path+"/reviews", api.CreatePullReviewOptions{Event: a.Event, Body: a.Body, CommitID: a.CommitID, Comments: a.Comments})
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "reply_to_thread", Description: "Reply, may resolve."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		CommentID int64  `json:"comment_id"`
		Body      string `json:"body"`
		Resolve   bool   `json:"resolve,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("pulls")
		if err != nil {
			return result("", err)
		}
		if a.CommentID <= 0 {
			return result("", errors.New("comment_id must be positive"))
		}
		text, err := c.json(ctx, "POST", fmt.Sprintf("%s/comments/%d/replies", path, a.CommentID), api.CreatePullReviewCommentReplyOptions{Body: a.Body, Resolve: a.Resolve})
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "resolve_thread", Description: "Resolve or reopen."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		CommentID int64 `json:"comment_id"`
		Resolved  bool  `json:"resolved"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		if a.CommentID <= 0 {
			return result("", errors.New("comment_id must be positive"))
		}
		action := "resolve"
		if !a.Resolved {
			action = "unresolve"
		}
		text, err := c.json(ctx, "POST", fmt.Sprintf("%s/pulls/comments/%d/%s", path, a.CommentID, action), nil)
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "read_path", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "File text or tree."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		Path string `json:"path,omitempty"`
		Ref  string `json:"ref,omitempty"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		text, err := c.json(ctx, "GET", path+"/contents/"+util.PathEscapeSegments(strings.Trim(a.Path, "/"))+"?ref="+url.QueryEscape(a.Ref), nil)
		if err != nil || strings.HasPrefix(text, "[") {
			return result(text, err)
		}
		var file api.ContentsResponse
		if err := json.Unmarshal([]byte(text), &file); err != nil {
			return result("", err)
		}
		if file.Type != "file" || file.Content == nil || file.Encoding == nil || *file.Encoding != "base64" {
			return result(text, nil) // symlinks, submodules and files over the API blob size limit
		}
		content, err := base64.StdEncoding.DecodeString(*file.Content)
		if err != nil {
			return result("", err)
		}
		if !utf8.Valid(content) {
			return result("", fmt.Errorf("%s is binary (%d bytes)", file.Path, file.Size))
		}
		return result(string(content), nil)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "compare", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Three-dot diff."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		Base string `json:"base"`
		Head string `json:"head"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		if a.Base == "" || a.Head == "" {
			return result("", errors.New("base and head are required"))
		}
		text, err := c.json(ctx, "GET", path+"/compare/"+util.PathEscapeSegments(a.Base+"..."+a.Head)+"?output=diff", nil)
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "commit_files", Description: "Commit text files."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		repository
		Branch    string `json:"branch,omitempty"`
		NewBranch string `json:"new_branch,omitempty"`
		Message   string `json:"message"`
		Files     []struct {
			Operation string `json:"operation" jsonschema:"create,update,rename,delete"`
			Path      string `json:"path"`
			Content   string `json:"content,omitempty"`
			SHA       string `json:"sha,omitempty"`
			FromPath  string `json:"from_path,omitempty"`
		} `json:"files"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path()
		if err != nil {
			return result("", err)
		}
		opts := api.ChangeFilesOptions{FileOptions: api.FileOptions{Message: a.Message, BranchName: a.Branch, NewBranchName: a.NewBranch}}
		for _, f := range a.Files {
			opts.Files = append(opts.Files, &api.ChangeFileOperation{Operation: f.Operation, Path: f.Path, ContentBase64: base64.StdEncoding.EncodeToString([]byte(f.Content)), SHA: f.SHA, FromPath: f.FromPath})
		}
		text, err := c.json(ctx, "POST", path+"/contents", opts)
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "upload_attachment", Description: "Attach base64."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		Name    string `json:"name"`
		Content string `json:"content"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("issues")
		if err != nil {
			return result("", err)
		}
		data, err := base64.StdEncoding.DecodeString(a.Content)
		if err != nil {
			return result("", err)
		}
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		part, err := writer.CreateFormFile("attachment", a.Name)
		if err != nil {
			return result("", err)
		}
		if _, err = part.Write(data); err != nil {
			return result("", err)
		}
		if err = writer.Close(); err != nil {
			return result("", err)
		}
		text, err := c.request(ctx, "POST", path+"/assets", writer.FormDataContentType(), &buf)
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "set_labels", Description: "Replace by name. [] clears."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		Labels []string `json:"labels"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("issues")
		if err != nil {
			return result("", err)
		}
		text, err := c.json(ctx, "PUT", path+"/labels", struct {
			Labels []string `json:"labels"`
		}{Labels: a.Labels})
		return result(text, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "wait_for_pr_change", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Description: "Wait 30s for changes."}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		pullInput
		Fingerprint string `json:"fingerprint"`
	},
	) (*mcp.CallToolResult, any, error) {
		path, err := a.path("pulls")
		if err != nil {
			return result("", err)
		}
		text, err := c.wait(ctx, path+"/readiness", a.Fingerprint, 30*time.Second)
		return result(text, err)
	})
	return s
}

func (c *client) wait(ctx context.Context, path, fingerprint string, timeout time.Duration) (string, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var text string
	for {
		var err error
		text, err = c.json(ctx, "GET", path, nil)
		if err != nil {
			return "", err
		}
		var readiness api.PullRequestReadiness
		if err = json.Unmarshal([]byte(text), &readiness); err != nil {
			return "", err
		}
		if readiness.Fingerprint != fingerprint {
			return text, nil
		}
		select {
		case <-ctx.Done():
			if parent.Err() != nil {
				return "", parent.Err()
			}
			return text, nil
		case <-ticker.C:
		}
	}
}
