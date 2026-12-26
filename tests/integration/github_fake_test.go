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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
	archive bool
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
	people  map[string]fakeUser // by token
	lines   map[int64]*fakeLine
	checks  map[string][]map[string]any // check runs by commit
	results map[string][]map[string]any // commit statuses, the newest first
	merges  map[string]*fakeMerge
	refuse  string // the reason GitHub gives for not merging
	stacks  []*fakeStack
	noRuns  bool             // the token may not read check runs
	noState bool             // the token may not read commit statuses
	runs    []map[string]any // workflow runs, the newest first, each with its jobs
	posts   []string
	id      int64          // GitHub's own id of the repository, a new one after it was deleted and made again
	was     string         // the name it had before it was renamed, GitHub redirects from there
	gone    map[int]int    // the status GitHub answers with for a deleted or transferred issue
	reader  bool           // the project's token can read and not write
	large   string         // a changed file whose diff GitHub does not show
	slow    bool           // answers 429 without saying more, like a proxy in front of GitHub
	calls   map[string]int // requests by what they are for
	stall   func(r *http.Request)
	fault   string
	status  int
}

// fakeLine is a review comment on a line
type fakeLine struct {
	ID      int64
	Issue   int
	Path    string
	Line    int
	Old     int // the line it was written on, Line is zero once that is out of the diff
	Body    string
	User    fakeUser
	ReplyTo int64
	Created time.Time
	Updated time.Time
}

type fakeMerge struct {
	Number int
	Method string
	User   fakeUser
	State  string // pending until edit calls land, or enqueued
	SHA    string
}

type fakeStack struct {
	Number int
	Pulls  []int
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

	Draft     bool
	Mergeable string
	Requested []fakeUser
	Merged    time.Time
	MergedBy  *fakeUser
	MergeSHA  string
	BaseSHA   string // where the base was when it was merged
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
		me: fakeUser{Login: "octo", ID: 501}, people: map[string]fakeUser{}, lines: map[int64]*fakeLine{},
		checks: map[string][]map[string]any{}, results: map[string][]map[string]any{}, merges: map[string]*fakeMerge{},
		id: 77, gone: map[int]int{}, calls: map[string]int{},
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
		tokens, limited, slow, stall := append(slices.Collect(maps.Keys(f.people)), f.token), f.limited, f.slow, f.stall
		if was := "/git/" + f.was + ".git"; basic && f.was != "" && strings.HasPrefix(r.URL.Path, was) {
			http.Redirect(w, r, "/git/"+f.owner+"/"+f.name+".git"+strings.TrimPrefix(r.URL.Path, was)+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()
		if stall != nil && !basic {
			stall(r)
		}
		if !slices.ContainsFunc(tokens, func(token string) bool {
			if basic {
				return r.Header.Get("Authorization") == "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
			}
			return r.Header.Get("Authorization") == "Bearer "+token
		}) {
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
		if slow && !basic {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// kind names a request without the parts that differ between two of the same kind
func (f *fakeGitHub) kind(r *http.Request) string {
	path := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/v3"), "/repos/"+f.owner+"/"+f.name)
	parts := strings.Split(path, "/")
	for at, part := range parts {
		if _, err := strconv.Atoi(part); err == nil || len(part) == 40 || strings.HasPrefix(part, "merge-") && at == len(parts)-1 && part != "merge-async" {
			parts[at] = "_"
		}
	}
	return r.Method + " " + cmp.Or(strings.Join(parts, "/"), "/")
}

// limit answers like GitHub does, an unchanged answer is a 304 that does not count
func (f *fakeGitHub) limit(w http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	f.api(rec, r)
	f.mu.Lock()
	defer f.mu.Unlock()
	kind := f.kind(r)
	f.calls["all "+kind]++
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
	f.calls["counted "+kind]++
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (f *fakeGitHub) tick() time.Time {
	f.clock = f.clock.Add(time.Second)
	return f.clock
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (f *fakeGitHub) issueJSON(i *fakeIssue) map[string]any {
	comments := 0
	for _, note := range f.notes {
		if note.Issue == i.Number {
			comments++
		}
	}
	m := map[string]any{
		"number": i.Number, "title": i.Title, "body": i.Body, "state": i.State, "user": i.User,
		"created_at": stamp(i.Created), "updated_at": stamp(i.Updated), "locked": false, "comments": comments,
	}
	if i.Head != "" {
		m["pull_request"] = map[string]any{"url": "x"}
	}
	return m
}

func (f *fakeGitHub) pullJSON(i *fakeIssue) map[string]any {
	m := f.issueJSON(i)
	repo := map[string]any{"id": f.id}
	stamped := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return stamp(t)
	}
	m["head"] = map[string]any{"ref": i.Head, "sha": i.HeadSHA, "label": f.owner + ":" + i.Head, "repo": repo}
	m["base"] = map[string]any{"ref": i.Base, "sha": cmp.Or(i.BaseSHA, f.revParse("refs/heads/"+i.Base)), "repo": repo}
	m["merged"], m["merged_at"], m["merge_commit_sha"], m["merged_by"] = !i.Merged.IsZero(), stamped(i.Merged), i.MergeSHA, i.MergedBy
	m["draft"], m["mergeable_state"], m["requested_reviewers"] = i.Draft, cmp.Or(i.Mergeable, "clean"), i.Requested
	for _, s := range f.stacks {
		if at := slices.Index(s.Pulls, i.Number); at >= 0 {
			m["stack"] = map[string]any{"id": s.Number, "number": s.Number, "position": at + 1, "size": len(s.Pulls)}
		}
	}
	return m
}

func (f *fakeGitHub) noteJSON(n *fakeNote) map[string]any {
	return map[string]any{"id": n.ID, "body": n.Body, "user": n.User, "created_at": stamp(n.Created), "updated_at": stamp(n.Updated)}
}

func (f *fakeGitHub) lineJSON(l *fakeLine) map[string]any {
	line := func(n int) any {
		if n == 0 {
			return nil
		}
		return n
	}
	return map[string]any{"id": l.ID, "path": l.Path, "line": line(l.Line), "original_line": line(l.Old), "body": l.Body, "user": l.User, "in_reply_to_id": l.ReplyTo, "created_at": stamp(l.Created), "updated_at": stamp(l.Updated)}
}

func (f *fakeGitHub) stackJSON(s *fakeStack) map[string]any {
	pulls := make([]map[string]any, 0, len(s.Pulls))
	for _, number := range s.Pulls {
		pulls = append(pulls, map[string]any{"number": number, "state": f.issues[number].State})
	}
	return map[string]any{"id": s.Number, "number": s.Number, "open": true, "pull_requests": pulls}
}

// stackError is what GitHub answers when pull requests do not build on each other
func (f *fakeGitHub) stackError(numbers []int) string {
	for at, number := range numbers {
		if f.issues[number] == nil {
			return fmt.Sprintf("#%d does not exist", number)
		}
		if at > 0 && f.issues[number].Base != f.issues[numbers[at-1]].Head {
			return fmt.Sprintf("#%d is not based on #%d", number, numbers[at-1])
		}
	}
	return ""
}

// land does what GitHub does some time after it accepted a merge, with every layer below
func (f *fakeGitHub) land(uuid string) {
	merge := f.merges[uuid]
	numbers := []int{merge.Number}
	for _, s := range f.stacks {
		if at := slices.Index(s.Pulls, merge.Number); at >= 0 {
			numbers = s.Pulls[:at+1]
		}
	}
	base := f.issues[numbers[0]].Base
	for _, number := range numbers {
		i := f.issues[number]
		if i.State != "open" {
			continue
		}
		i.BaseSHA = f.revParse("refs/heads/" + base)
		tree := f.git("rev-parse", i.HeadSHA+"^{tree}")
		args := []string{"-c", "user.name=octo", "-c", "user.email=octo@example.com", "commit-tree", tree, "-m", i.Title, "-p", f.revParse("refs/heads/" + base)}
		if merge.Method == "merge" {
			args = append(args, "-p", i.HeadSHA)
		}
		merge.SHA = f.git(args...)
		f.git("update-ref", "refs/heads/"+base, merge.SHA)
		i.State, i.Merged, i.MergeSHA, i.MergedBy, i.Updated = "closed", f.tick(), merge.SHA, &merge.User, f.clock
	}
	merge.State = "merged"
}

// page cuts a list like GitHub, with a Link header that says how many pages there are
func (f *fakeGitHub) page(w http.ResponseWriter, r *http.Request, list []any) []any {
	query := r.URL.Query()
	size, _ := strconv.Atoi(query.Get("per_page"))
	size = cmp.Or(size, 30)
	number, _ := strconv.Atoi(query.Get("page"))
	number = cmp.Or(number, 1)
	last := (len(list) + size - 1) / size
	if number < last {
		link := func(page int, rel string) string {
			query.Set("page", strconv.Itoa(page))
			return fmt.Sprintf(`<%s%s?%s>; rel="%s"`, f.srv.URL, r.URL.Path, query.Encode(), rel)
		}
		w.Header().Set("Link", link(number+1, "next")+", "+link(last, "last"))
	}
	return list[min((number-1)*size, len(list)):min(number*size, len(list))]
}

func list[T any](items []T) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func since(r *http.Request) time.Time {
	t, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
	return t
}

func (f *fakeGitHub) addNote(number int, body string, user fakeUser) *fakeNote {
	f.nextID++
	n := &fakeNote{ID: f.nextID, Issue: number, Body: body, User: user, Created: f.tick()}
	n.Updated = n.Created
	f.notes[n.ID] = n
	f.issues[number].Updated = n.Updated
	return n
}

func (f *fakeGitHub) addLine(l *fakeLine) *fakeLine {
	f.nextID++
	l.ID, l.Created = f.nextID, f.tick()
	l.Updated, l.Old = l.Created, cmp.Or(l.Old, l.Line)
	f.lines[l.ID] = l
	f.issues[l.Issue].Updated = l.Updated
	return l
}

func (f *fakeGitHub) addIssue(number int, title string, user fakeUser) *fakeIssue {
	i := &fakeIssue{Number: number, Title: title, State: "open", User: user, Created: f.tick()}
	i.Updated = i.Created
	f.issues[number] = i
	return i
}

// rename moves the repository, its old name keeps redirecting
func (f *fakeGitHub) rename(owner, name string) {
	from := f.bare()
	f.was, f.owner, f.name = f.owner+"/"+f.name, owner, name
	require.NoError(f.t, os.MkdirAll(filepath.Dir(f.bare()), 0o700))
	require.NoError(f.t, os.Rename(from, f.bare()))
}

// addPull opens a pull request on GitHub from a new commit on head
func (f *fakeGitHub) addPull(number int, title, head, base string, user fakeUser) *fakeIssue {
	sha := f.commit(head, f.revParse("refs/heads/"+base), head+".txt", head)
	f.git("update-ref", fmt.Sprintf("refs/pull/%d/head", number), sha)
	i := &fakeIssue{Number: number, Title: title, State: "open", User: user, Created: f.tick(), Head: head, Base: base, HeadSHA: sha}
	i.Updated = i.Created
	f.issues[number] = i
	return i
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
