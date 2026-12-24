// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/commitstatus"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindings(t *testing.T) { onGiteaRun(t, testFindings) }

func testFindings(t *testing.T, _ *url.URL) {
	session := loginUser(t, "user2")
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository)
	agent := &auth_model.AccessToken{UID: 2, Name: "agent", Scope: auth_model.AccessTokenScopeAll, AgentIdentity: &api.AgentIdentity{Agent: "Reviewer"}}
	require.NoError(t, auth_model.NewAccessToken(t.Context(), agent))
	const repo = "/api/v1/repos/user2/repo1"

	call := func(t *testing.T, method, path, token string, body, out any, status int) {
		t.Helper()
		resp := MakeRequest(t, NewRequestWithJSON(t, method, repo+path, body).AddTokenAuth(token), status)
		if out != nil {
			DecodeJSON(t, resp, out)
		}
	}
	list := func(t *testing.T, path string) (found []api.Finding) {
		t.Helper()
		call(t, "GET", path, token, nil, &found, http.StatusOK)
		return found
	}
	writeFile := func(t *testing.T, branch, newBranch, sha, content string) *api.FileResponse {
		t.Helper()
		var out api.FileResponse
		call(t, "PUT", "/contents/scan.go", token, api.UpdateFileOptions{
			FileOptions:   api.FileOptions{BranchName: branch, NewBranchName: newBranch},
			SHA:           sha,
			ContentBase64: base64.StdEncoding.EncodeToString([]byte(content)),
		}, &out, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[sha == ""])
		return &out
	}
	check := func(t *testing.T, sha, name string) api.CommitStatus {
		t.Helper()
		var statuses []api.CommitStatus
		call(t, "GET", "/statuses/"+sha, token, nil, &statuses, http.StatusOK)
		for _, s := range statuses { // the newest is first
			if s.Context == name {
				return s
			}
		}
		t.Fatalf("no %s check", name)
		return api.CommitStatus{}
	}
	sarif := func(line int) string {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = fmt.Fprintf(w, `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"Demo"}},"results":[
			{"ruleId":"planted","level":"error","message":{"text":"planted <b>problem</b>"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"scan.go"},"region":{"startLine":%d}}}]}]}]}`, line)
		require.NoError(t, w.Close())
		return base64.StdEncoding.EncodeToString(buf.Bytes())
	}

	first := writeFile(t, "master", "scan", "", "package scan\n\nvar password = 1\n")
	var pr api.PullRequest
	call(t, "POST", "/pulls", token, api.CreatePullRequestOption{Title: "Scan", Head: "scan", Base: "master"}, &pr, http.StatusCreated)
	pull := fmt.Sprintf("/pulls/%d", pr.Index)
	ref := fmt.Sprintf("refs/pull/%d/head", pr.Index)
	filesPage := func(t *testing.T, style string) *HTMLDoc {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"+pull+"/files?style="+style), http.StatusOK).Body)
	}

	// the same result twice, by both upload routes, is one finding on its line and one check
	call(t, "POST", "/code-scanning/sarifs", token, api.UploadSARIFOption{CommitSHA: first.Commit.SHA, Ref: ref, SARIF: sarif(3)}, nil, http.StatusAccepted)
	var upload api.SARIFUpload
	call(t, "PUT", "/code-scanning/analysis", token, api.UploadSARIFActionOption{CommitOID: first.Commit.SHA, Ref: strings.Replace(ref, "/head", "/merge", 1), SARIF: sarif(3)}, &upload, http.StatusAccepted)
	var state api.SARIFUploadStatus
	call(t, "GET", "/code-scanning/sarifs/"+upload.ID, token, nil, &state, http.StatusOK)
	assert.Equal(t, "complete", state.ProcessingStatus)
	found := list(t, pull+"/findings")
	require.Len(t, found, 1)
	assert.Equal(t, "scan.go:3", fmt.Sprintf("%s:%d", found[0].Path, found[0].Line))
	assert.Equal(t, commitstatus.CommitStatusFailure, check(t, first.Commit.SHA, "scan/Demo").State)
	for _, style := range []string{"unified", "split"} {
		doc := filesPage(t, style)
		row := doc.Find(".diff-finding-cell")
		require.Equal(t, 1, row.Length(), style)
		assert.Contains(t, row.Text(), "planted <b>problem</b>")
		assert.Equal(t, 1, row.Parent().Prev().Find(`[data-line-num="3"]`).Length(), style)
		assert.Equal(t, 1, doc.Find("#findings .diff-finding").Length())
	}

	// the line moves in a new commit, and the older commit's report arrives last
	second := writeFile(t, "scan", "", first.Content.SHA, "package scan\n\n// a new comment\nvar password = 1\n")
	call(t, "POST", "/code-scanning/sarifs", token, api.UploadSARIFOption{CommitSHA: second.Commit.SHA, Ref: ref, SARIF: sarif(4)}, nil, http.StatusAccepted)
	call(t, "POST", "/code-scanning/sarifs", token, api.UploadSARIFOption{CommitSHA: first.Commit.SHA, Ref: ref, SARIF: sarif(3)}, nil, http.StatusAccepted)
	moved := list(t, pull+"/findings")
	require.Len(t, moved, 1)
	assert.Equal(t, found[0].ID, moved[0].ID)
	assert.Equal(t, 4, moved[0].Line)

	// an agent can report but not dismiss, and a dismissed finding stays away
	call(t, "PATCH", fmt.Sprintf("/findings/%d", found[0].ID), agent.Token, api.EditFindingOption{State: "dismissed"}, nil, http.StatusForbidden)
	session.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/user2/repo1%s/findings/%d/dismiss", pull, found[0].ID)), http.StatusOK)
	assert.Equal(t, commitstatus.CommitStatusSuccess, check(t, second.Commit.SHA, "scan/Demo").State)
	call(t, "POST", "/code-scanning/sarifs", token, api.UploadSARIFOption{CommitSHA: second.Commit.SHA, Ref: ref, SARIF: sarif(4)}, nil, http.StatusAccepted)
	assert.Equal(t, api.FindingStateDismissed, list(t, pull+"/findings")[0].State)
	assert.Zero(t, filesPage(t, "unified").Find(".diff-finding-cell").Length())

	// a bot's next report closes what it leaves out, but nothing of another account
	report := api.ReplaceFindingsOption{Source: "Reviewer", CommitSHA: second.Commit.SHA, Findings: []api.ReportedFinding{
		{Path: "scan.go", Line: 1, Severity: "warning", Message: strings.Repeat("x", 4001)}, {Path: "scan.go", Line: 4, Severity: "note", Message: "second"},
	}}
	response := MakeRequest(t, NewRequestWithJSON(t, "PUT", repo+pull+"/findings", report).AddTokenAuth(agent.Token), http.StatusOK)
	assert.Equal(t, "true", response.Header().Get("X-Cearta-Truncated"))
	call(t, "PUT", pull+"/findings", agent.Token, map[string]string{"source": "Reviewer", "commit_sha": second.Commit.SHA}, nil, http.StatusUnprocessableEntity)
	admin := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteRepository)
	call(t, "PUT", pull+"/findings", admin, api.ReplaceFindingsOption{Source: "Reviewer", CommitSHA: second.Commit.SHA, Findings: []api.ReportedFinding{}}, nil, http.StatusOK)
	assert.Len(t, list(t, pull+"/findings"), 3)
	report.Findings = report.Findings[1:]
	call(t, "PUT", pull+"/findings", agent.Token, report, nil, http.StatusOK)
	assert.Len(t, list(t, pull+"/findings"), 2)
	report.CommitSHA = first.Commit.SHA
	call(t, "PUT", pull+"/findings", agent.Token, report, nil, http.StatusConflict)

	reader := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
	call(t, "PUT", pull+"/findings", reader, report, nil, http.StatusForbidden)
	call(t, "GET", "/findings", reader, nil, nil, http.StatusForbidden)
	call(t, "GET", pull+"/findings", reader, nil, nil, http.StatusOK)

	// what the target branch already has is not blamed on the pull request
	call(t, "PATCH", fmt.Sprintf("/findings/%d", found[0].ID), token, api.EditFindingOption{State: "open"}, nil, http.StatusOK)
	base := writeFile(t, "master", "", "", "package scan\n\nvar password = 1\n")
	call(t, "POST", "/code-scanning/sarifs", token, api.UploadSARIFOption{CommitSHA: base.Commit.SHA, Ref: "refs/heads/master", SARIF: sarif(3)}, nil, http.StatusAccepted)
	call(t, "POST", "/code-scanning/sarifs", token, api.UploadSARIFOption{CommitSHA: second.Commit.SHA, Ref: ref, SARIF: sarif(4)}, nil, http.StatusAccepted)
	assert.Equal(t, commitstatus.CommitStatusSuccess, check(t, second.Commit.SHA, "scan/Demo").State)
	assert.Len(t, list(t, "/findings"), 1)

	require.NoError(t, branchroom_model.DeleteFindingsOfRepo(t.Context(), 1))
	unittest.AssertNotExistsBean(t, &branchroom_model.Scan{RepoID: 1})
	unittest.AssertNotExistsBean(t, &branchroom_model.Finding{Path: "scan.go"})
}
