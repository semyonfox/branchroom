// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"gitea.dev/cli/stack"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/queue"
	api "gitea.dev/modules/structs"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

type stackAPI struct{ base, token string }

func (a stackAPI) Request(ctx context.Context, method, path string, in, out any) (int, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+"api/v1"+path, strings.NewReader(string(body)))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "token "+a.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode >= 300 {
		return 0, stackAPIError{resp.StatusCode, string(data)}
	}
	if out != nil && len(data) > 0 {
		err = json.Unmarshal(data, out)
	}
	return resp.StatusCode, err
}

type stackAPIError struct {
	status int
	body   string
}

func (e stackAPIError) Error() string   { return e.body }
func (e stackAPIError) HTTPStatus() int { return e.status }

// TestStackMergeBottomUp lands three stacked pull requests one by one with the real client. After each merge the
// layers above must hold their own commit only, whatever the style made of the merged one.
func TestStackMergeBottomUp(t *testing.T) {
	for _, style := range []repo_model.MergeStyle{repo_model.MergeStyleMerge, repo_model.MergeStyleSquash, repo_model.MergeStyleRebase} {
		onGiteaRun(t, func(t *testing.T, u *url.URL) {
			owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			token := getUserToken(t, owner.Name, auth_model.AccessTokenScopeWriteRepository)
			repo, err := repo_service.CreateRepository(t.Context(), owner, owner, repo_service.CreateRepoOptions{Name: "stack-" + string(style), DefaultBranch: "main", AutoInit: true, Readme: "Default"})
			require.NoError(t, err)
			remote := *u
			remote.User = url.UserPassword(owner.Name, token)
			remote.Path = repo.FullName() + ".git"

			dir := t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				out, stderr, err := gitcmd.NewCommand().AddArguments(gitcmd.ToTrustedCmdArgs(args)...).WithDir(dir).RunStdString(t.Context())
				require.NoError(t, err, stderr)
				return strings.TrimSpace(out)
			}
			git("clone", remote.String(), ".")
			git("config", "user.name", "Stack")
			git("config", "user.email", "stack@example.com")
			layers := []string{"one", "two", "three"}
			for _, name := range layers {
				git("switch", "-c", name)
				require.NoError(t, os.WriteFile(dir+"/"+name+".txt", []byte(name+"\n"), 0o600))
				git("add", ".")
				git("commit", "-m", "add "+name)
			}

			t.Chdir(dir)
			command := func(args ...string) error {
				t.Helper()
				cmd := stack.Command(func(context.Context) (stack.API, error) { return stackAPI{u.String(), token}, nil })
				cmd.ExitErrHandler = func(context.Context, *cli.Command, error) {}
				return cmd.Run(t.Context(), append([]string{"stack"}, args...))
			}
			run := func(args ...string) {
				t.Helper()
				require.NoError(t, command(args...), args)
			}
			run("submit")
			if style == repo_model.MergeStyleMerge {
				setState := func(state string) {
					t.Helper()
					_, err := (stackAPI{u.String(), token}).Request(t.Context(), http.MethodPatch, "/repos/"+repo.FullName()+"/pulls/2", map[string]string{"state": state}, nil)
					require.NoError(t, err)
				}
				setState("closed")
				require.ErrorContains(t, command("sync", "--dry-run"), "closed")
				setState("open")
				run("sync", "--dry-run")
				git("switch", "-c", "sibling", "one")
				require.NoError(t, os.WriteFile(dir+"/sibling.txt", []byte("sibling\n"), 0o600))
				git("add", "sibling.txt")
				git("commit", "-m", "add sibling")
				run("submit")
				git("switch", "three")
			}
			for i, name := range layers {
				require.NoError(t, queue.GetManager().FlushAll(t.Context(), 10*time.Second)) // the conflict check decides whether it can merge
				run("merge", "--style", string(style))
				if style == repo_model.MergeStyleSquash && i == 0 {
					require.NoError(t, queue.GetManager().FlushAll(t.Context(), 10*time.Second))
					assert.ErrorIs(t, command("merge", "--dry-run"), stack.ErrBlocked)
					// the old branch name is already in use again
					git("push", "origin", "two:refs/heads/one")
					require.NoError(t, queue.GetManager().FlushAll(t.Context(), 10*time.Second))
					hook := dir + "/.git/hooks/pre-push"
					require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700))
					require.ErrorContains(t, command("sync"), "nothing was pushed")
					require.NoError(t, os.Remove(hook))
					assert.Equal(t, "add two", git("log", "--format=%s", "origin/main..two"))
				}
				run("sync")
				git("fetch", "origin")
				assert.Equal(t, name, git("show", "origin/main:"+name+".txt"))
				below := "origin/main"
				for _, above := range layers[i+1:] {
					assert.Equal(t, "add "+above, git("log", "--format=%s", below+"..origin/"+above), "%s after merging %s", above, name)
					below = "origin/" + above
				}
			}
			for _, name := range layers {
				assert.Equal(t, 1, strings.Count(git("log", "--no-merges", "--format=%s", "origin/main")+"\n", "add "+name), "%s landed once", name)
			}
		})
	}
}

func TestStackLongAfterSquash(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: repo.OwnerID})
		ctx := NewAPITestContext(t, owner.Name, repo.Name, auth_model.AccessTokenScopeWriteRepository)
		create := func(base, head string) api.PullRequest {
			t.Helper()
			testCreateFileInBranch(t, owner, repo, createFileInBranchOptions{OldBranch: base, NewBranch: head}, map[string]string{head + ".txt": head})
			pr, err := doAPICreatePullRequest(ctx, owner.Name, repo.Name, base, head)(t)
			require.NoError(t, err)
			return pr
		}
		parent := create(repo.DefaultBranch, "bottom")
		child := create("bottom", "second")
		// only the first layer's readiness is requested, the rest just extend the chain
		base := "second"
		for i := range 48 {
			index := child.Index + int64(i) + 1
			head := fmt.Sprintf("layer%d", index)
			issue := &issues_model.Issue{RepoID: repo.ID, Index: index, Title: head, IsPull: true, PosterID: owner.ID}
			require.NoError(t, db.Insert(t.Context(), issue))
			require.NoError(t, db.Insert(t.Context(), &issues_model.PullRequest{IssueID: issue.ID, Index: index, HeadRepoID: repo.ID, BaseRepoID: repo.ID, BaseBranch: base, HeadBranch: head}))
			base = head
		}
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d/merge", parent.Index), map[string]any{"do": "squash", "delete_branch_after_merge": true}).AddTokenAuth(ctx.Token)
		MakeRequest(t, req, http.StatusOK)
		require.NoError(t, queue.GetManager().FlushAll(t.Context(), 10*time.Second))
		resp := MakeRequest(t, NewRequestf(t, "GET", "/api/v1/repos/user2/repo1/pulls/%d/stack?limit=1", child.Index), http.StatusOK)
		st := DecodeJSON(t, resp, api.PullRequestStack{})
		require.True(t, st.Partial)
		assert.Equal(t, 16, st.Total)
		assert.Equal(t, &api.PullRequestStackNext{Action: api.StackRebase, Base: repo.DefaultBranch, Index: child.Index, MergedIndex: parent.Index}, st.Next)
	})
}
