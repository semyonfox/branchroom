// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/services/githubsync"

	"github.com/stretchr/testify/require"
)

// fakeGitHub answers the part of GitHub's REST API that sync uses, and serves Git over HTTP from local bare repositories
type fakeGitHub struct {
	t       *testing.T
	srv     *httptest.Server
	root    string
	owner   string
	name    string
	mu      sync.Mutex
	token   string
	private bool
	clock   time.Time
	nextID  int64
	issues  map[int]*fakeIssue
	notes   map[int64]*fakeNote
	reviews map[int][]*fakeReview
	writes  int
	limited bool
	left    int  // calls left this hour, 0 sends no limit headers
	counted int  // answers GitHub would count against the limit
	dropped bool // the next write is stored and then answered with 502, like a connection lost after GitHub acted
	me      fakeUser
}

type fakeUser struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

type fakeIssue struct {
	Number  int
	Title   string
	Body    string
	State   string
	User    fakeUser
	Created time.Time
	Updated time.Time
	Head    string // a branch for a pull request
	Base    string
	HeadSHA string
}

type fakeNote struct {
	ID      int64
	Issue   int
	Body    string
	User    fakeUser
	Created time.Time
	Updated time.Time
}

type fakeReview struct {
	ID       int64    `json:"id"`
	State    string   `json:"state"`
	Body     string   `json:"body"`
	User     fakeUser `json:"user"`
	Submit   string   `json:"submitted_at"`
	CommitID string   `json:"commit_id"`
}

func newFakeGitHub(t *testing.T, owner, name string) *fakeGitHub {
	f := &fakeGitHub{
		t: t, root: t.TempDir(), owner: owner, name: name, token: "fake-token", private: true,
		clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nextID: 1000,
		issues: map[int]*fakeIssue{}, notes: map[int64]*fakeNote{}, reviews: map[int][]*fakeReview{},
		me: fakeUser{Login: "octo", ID: 501},
	}
	gitPath, err := exec.LookPath("git")
	require.NoError(t, err)
	mux := http.NewServeMux()
	gitBackend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Root: "/git", Env: []string{"GIT_PROJECT_ROOT=" + f.root, "GIT_HTTP_EXPORT_ALL=1"}}
	mux.Handle("/git/", f.auth(true, gitBackend))
	mux.Handle("/api/v3/", f.auth(false, http.HandlerFunc(f.limit)))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	t.Cleanup(test.MockVariableValue(&githubsync.APIBaseURL, f.srv.URL+"/"))
	t.Cleanup(test.MockVariableValue(&githubsync.GitBaseURL, f.srv.URL+"/git/"))
	return f
}

func (f *fakeGitHub) bare() string { return filepath.Join(f.root, f.owner, f.name+".git") }

func (f *fakeGitHub) auth(basic bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		want, limited := f.token, f.limited
		f.mu.Unlock()
		if basic {
			want = "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+want))
		} else {
			want = "Bearer " + want
		}
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		if limited && !basic {
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limit answers like GitHub does, an unchanged answer is a 304 that does not count
func (f *fakeGitHub) limit(w http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	f.api(rec, r)
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.Copy(w.Header(), rec.Header())
	if f.left > 0 {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(f.left))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	}
	if r.Method == http.MethodGet && rec.Code == http.StatusOK {
		sorted := slices.Sorted(slices.Values(rec.Body.Bytes())) // the encoder writes map keys in random order
		etag := fmt.Sprintf(`W/"%x"`, sha256.Sum256(sorted))
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	f.counted++
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (f *fakeGitHub) tick() time.Time {
	f.clock = f.clock.Add(time.Second)
	return f.clock
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (f *fakeGitHub) issueJSON(i *fakeIssue) map[string]any {
	m := map[string]any{
		"number": i.Number, "title": i.Title, "body": i.Body, "state": i.State, "user": i.User,
		"created_at": stamp(i.Created), "updated_at": stamp(i.Updated), "locked": false,
	}
	if i.Head != "" {
		m["pull_request"] = map[string]any{"url": "x"}
	}
	return m
}

func (f *fakeGitHub) pullJSON(i *fakeIssue) map[string]any {
	m := f.issueJSON(i)
	repo := map[string]any{"id": 77}
	m["head"] = map[string]any{"ref": i.Head, "sha": i.HeadSHA, "label": f.owner + ":" + i.Head, "repo": repo}
	m["base"] = map[string]any{"ref": i.Base, "repo": repo}
	m["merged"] = false
	return m
}

func (f *fakeGitHub) noteJSON(n *fakeNote) map[string]any {
	return map[string]any{"id": n.ID, "body": n.Body, "user": n.User, "created_at": stamp(n.Created), "updated_at": stamp(n.Updated)}
}

func since(r *http.Request) time.Time {
	t, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
	return t
}

func (f *fakeGitHub) api(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := "/api/v3/repos/" + f.owner + "/" + f.name
	path := r.URL.Path
	var out any
	status := http.StatusOK
	var body map[string]any
	if r.Body != nil && r.Method != http.MethodGet {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	str := func(k string) string { s, _ := body[k].(string); return s }
	parts := strings.Split(strings.Trim(strings.TrimPrefix(path, prefix), "/"), "/")
	switch {
	case path == "/api/v3/user":
		out = f.me
	case path == prefix && r.Method == http.MethodGet:
		out = map[string]any{"id": 77, "name": f.name, "full_name": f.owner + "/" + f.name, "private": f.private, "default_branch": "main", "permissions": map[string]bool{"push": true, "pull": true}}
	case !strings.HasPrefix(path, prefix+"/"):
		status = http.StatusNotFound
	case parts[0] == "issues" && len(parts) == 1 && r.Method == http.MethodGet:
		// sorted by updated ascending like GitHub with sort=updated&direction=asc
		issues := slices.SortedFunc(maps.Values(f.issues), func(a, b *fakeIssue) int { return cmp.Or(a.Updated.Compare(b.Updated), a.Number-b.Number) })
		list := []map[string]any{}
		if r.URL.Query().Get("sort") == "created" { // newest first, one per page
			issues = slices.SortedFunc(maps.Values(f.issues), func(a, b *fakeIssue) int { return b.Number - a.Number })
			issues = issues[:min(len(issues), 1)]
		}
		for _, i := range issues {
			if !i.Updated.Before(since(r)) {
				list = append(list, f.issueJSON(i))
			}
		}
		out = list
	case parts[0] == "issues" && len(parts) == 1 && r.Method == http.MethodPost:
		i := &fakeIssue{Number: len(f.issues) + 1, Title: str("title"), Body: str("body"), State: "open", User: f.me, Created: f.tick()}
		i.Updated = i.Created
		f.issues[i.Number] = i
		f.writes++
		out, status = f.issueJSON(i), http.StatusCreated
	case parts[0] == "pulls" && len(parts) == 1 && r.Method == http.MethodPost:
		i := &fakeIssue{Number: len(f.issues) + 1, Title: str("title"), Body: str("body"), State: "open", User: f.me, Created: f.tick(), Head: str("head"), Base: str("base")}
		i.Updated = i.Created
		i.HeadSHA = f.revParse("refs/heads/" + i.Head)
		f.issues[i.Number] = i
		f.writes++
		out, status = f.pullJSON(i), http.StatusCreated
	case parts[0] == "issues" && parts[1] == "comments" && r.Method == http.MethodPatch:
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		n := f.notes[id]
		n.Body, n.Updated = str("body"), f.tick()
		f.issues[n.Issue].Updated = n.Updated
		f.writes++
		out = f.noteJSON(n)
	default:
		number, _ := strconv.Atoi(parts[1])
		i := f.issues[number]
		if i == nil {
			status = http.StatusNotFound
			break
		}
		sub := ""
		if len(parts) > 2 {
			sub = parts[2]
		}
		switch {
		case len(parts) == 2 && parts[0] == "issues" && r.Method == http.MethodPatch:
			if _, ok := body["title"]; ok {
				i.Title = str("title")
			}
			if _, ok := body["body"]; ok {
				i.Body = str("body")
			}
			if _, ok := body["state"]; ok {
				i.State = str("state")
			}
			i.Updated = f.tick()
			f.writes++
			out = f.issueJSON(i)
		case len(parts) == 2 && parts[0] == "pulls":
			out = f.pullJSON(i)
		case parts[0] == "issues" && sub == "comments" && r.Method == http.MethodGet:
			list := []map[string]any{}
			for id := int64(1000); id <= f.nextID; id++ {
				if n := f.notes[id]; n != nil && n.Issue == number && !n.Updated.Before(since(r)) {
					list = append(list, f.noteJSON(n))
				}
			}
			out = list
		case parts[0] == "issues" && sub == "comments" && r.Method == http.MethodPost:
			out, status = f.noteJSON(f.addNote(number, str("body"), f.me)), http.StatusCreated
			f.writes++
		case parts[0] == "pulls" && sub == "reviews" && r.Method == http.MethodGet:
			out = f.reviews[number]
		case parts[0] == "pulls" && sub == "reviews" && r.Method == http.MethodPost:
			f.nextID++
			rv := &fakeReview{ID: f.nextID, State: map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}[str("event")], Body: str("body"), User: f.me, Submit: stamp(f.tick())}
			f.reviews[number] = append(f.reviews[number], rv)
			i.Updated = f.clock
			f.writes++
			out, status = rv, http.StatusOK
		case parts[0] == "pulls" && sub == "comments":
			out = []any{}
		default:
			status = http.StatusNotFound
		}
	}
	if f.dropped && r.Method != http.MethodGet && status < 300 {
		f.dropped = false
		http.Error(w, "upstream connection lost", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if out == nil {
		out = map[string]string{"message": "Not Found"}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeGitHub) addNote(number int, body string, user fakeUser) *fakeNote {
	f.nextID++
	n := &fakeNote{ID: f.nextID, Issue: number, Body: body, User: user, Created: f.tick()}
	n.Updated = n.Created
	f.notes[n.ID] = n
	f.issues[number].Updated = n.Updated
	return n
}

// edit changes GitHub's state the way a person on GitHub would
func (f *fakeGitHub) edit(fn func(f *fakeGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeGitHub) git(args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", f.bare()}, args...)...).CombinedOutput()
	require.NoError(f.t, err, "%s", out)
	return strings.TrimSpace(string(out))
}

func (f *fakeGitHub) revParse(ref string) string {
	out, err := exec.Command("git", "-C", f.bare(), "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// seed makes GitHub's repository a copy of a local one
func (f *fakeGitHub) seed(localPath string) {
	out, err := exec.Command("git", "clone", "--bare", "--quiet", localPath, f.bare()).CombinedOutput()
	require.NoError(f.t, err, "%s", out)
	f.git("config", "http.receivepack", "true")
}

// commit adds a commit on GitHub's branch, from parent when it is not empty
func (f *fakeGitHub) commit(branch, parent, file, content string) string {
	blob := f.gitStdin(content, "hash-object", "-w", "--stdin")
	base := parent
	if base == "" {
		base = f.revParse("refs/heads/" + branch)
	}
	tree := f.gitStdin(fmt.Sprintf("100644 blob %s\t%s\n", blob, file), "mktree")
	if base != "" {
		// keep the parent's files and add the new one
		listing := f.git("ls-tree", base)
		tree = f.gitStdin(listing+"\n"+fmt.Sprintf("100644 blob %s\t%s\n", blob, file), "mktree")
	}
	args := []string{"-c", "user.name=octo", "-c", "user.email=octo@example.com", "commit-tree", tree, "-m", "GitHub " + file}
	if base != "" {
		args = append(args, "-p", base)
	}
	sha := f.git(args...)
	f.git("update-ref", "refs/heads/"+branch, sha)
	return sha
}

func (f *fakeGitHub) gitStdin(stdin string, args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", f.bare()}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	require.NoError(f.t, err, "%s", out)
	return strings.TrimSpace(string(out))
}
