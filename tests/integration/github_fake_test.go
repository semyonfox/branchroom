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
	people  map[string]fakeUser // by token
	lines   map[int64]*fakeLine
	checks  map[string][]map[string]any // check runs by commit
	results map[string][]map[string]any // commit statuses, the newest first
	merges  map[string]*fakeMerge
	refuse  string // the reason GitHub gives for not merging
	stacks  []*fakeStack
	noRuns  bool // the token may not read check runs
	posts   []string
}

// fakeLine is a review comment on a line
type fakeLine struct {
	ID      int64
	Issue   int
	Path    string
	Line    int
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
		tokens, limited := append(slices.Collect(maps.Keys(f.people)), f.token), f.limited
		f.mu.Unlock()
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
	stamped := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return stamp(t)
	}
	m["head"] = map[string]any{"ref": i.Head, "sha": i.HeadSHA, "label": f.owner + ":" + i.Head, "repo": repo}
	m["base"] = map[string]any{"ref": i.Base, "repo": repo}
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
	return map[string]any{"id": l.ID, "path": l.Path, "line": l.Line, "body": l.Body, "user": l.User, "in_reply_to_id": l.ReplyTo, "created_at": stamp(l.Created), "updated_at": stamp(l.Updated)}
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
	numbers := func(k string) (out []int) {
		values, _ := body[k].([]any)
		for _, v := range values {
			n, _ := v.(float64)
			out = append(out, int(n))
		}
		return out
	}
	me, ok := f.people[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok {
		me = f.me
	}
	fail := func(code int, message string) { status, out = code, map[string]string{"message": message} }
	parts := strings.Split(strings.Trim(strings.TrimPrefix(path, prefix), "/"), "/")
	switch {
	case path == "/api/v3/user":
		out = me
	case path == prefix && r.Method == http.MethodGet:
		out = map[string]any{"id": 77, "name": f.name, "full_name": f.owner + "/" + f.name, "private": f.private, "default_branch": "main", "permissions": map[string]bool{"push": true, "pull": true}}
	case !strings.HasPrefix(path, prefix+"/"):
		status = http.StatusNotFound
	case parts[0] == "issues" && len(parts) == 1 && r.Method == http.MethodGet:
		// sorted by updated ascending like GitHub with sort=updated&direction=asc
		issues := slices.SortedFunc(maps.Values(f.issues), func(a, b *fakeIssue) int { return cmp.Or(a.Updated.Compare(b.Updated), a.Number-b.Number) })
		if r.URL.Query().Get("sort") == "created" { // newest first
			issues = slices.SortedFunc(maps.Values(f.issues), func(a, b *fakeIssue) int { return b.Number - a.Number })
		}
		found := []any{}
		for _, i := range issues {
			if !i.Updated.Before(since(r)) {
				found = append(found, f.issueJSON(i))
			}
		}
		out = f.page(w, r, found)
	case parts[0] == "pulls" && len(parts) == 1 && r.Method == http.MethodGet:
		found := []any{}
		for _, number := range slices.Sorted(maps.Keys(f.issues)) {
			if f.issues[number].Head != "" {
				found = append(found, f.pullJSON(f.issues[number]))
			}
		}
		out = f.page(w, r, found)
	case parts[0] == "releases":
		out = []any{}
	case len(parts) == 3 && parts[0] == "commits" && parts[2] == "check-runs":
		if f.noRuns {
			fail(http.StatusForbidden, "Resource not accessible by personal access token")
			break
		}
		out = map[string]any{"total_count": len(f.checks[parts[1]]), "check_runs": f.page(w, r, list(f.checks[parts[1]]))}
	case len(parts) == 3 && parts[0] == "commits" && parts[2] == "status":
		out = map[string]any{"state": "pending", "statuses": f.page(w, r, list(f.results[parts[1]]))}
	case parts[0] == "statuses" && r.Method == http.MethodPost:
		body["creator"] = me
		f.results[parts[1]] = append([]map[string]any{body}, f.results[parts[1]]...)
		f.writes++
		out, status = body, http.StatusCreated
	case parts[0] == "stacks" && len(parts) == 1 && r.Method == http.MethodGet:
		number, _ := strconv.Atoi(r.URL.Query().Get("pull_request"))
		found := []any{}
		for _, s := range f.stacks {
			if number == 0 || slices.Contains(s.Pulls, number) {
				found = append(found, f.stackJSON(s))
			}
		}
		out = f.page(w, r, found)
	case parts[0] == "stacks" && r.Method == http.MethodPost:
		s := &fakeStack{Number: len(f.stacks) + 1}
		if len(parts) == 3 {
			number, _ := strconv.Atoi(parts[1])
			s = f.stacks[number-1]
		}
		f.posts = append(f.posts, strings.Join(parts, "/"))
		pulls := append(slices.Clone(s.Pulls), numbers("pull_requests")...)
		if reason := f.stackError(pulls); reason != "" {
			fail(http.StatusUnprocessableEntity, reason)
			break
		}
		if s.Pulls = pulls; len(parts) == 1 {
			f.stacks = append(f.stacks, s)
		}
		f.writes++
		out, status = f.stackJSON(s), http.StatusCreated
	case len(parts) == 2 && parts[0] == "issues" && parts[1] == "comments":
		found := []any{}
		for _, id := range slices.Sorted(maps.Keys(f.notes)) {
			found = append(found, f.noteJSON(f.notes[id]))
		}
		out = f.page(w, r, found)
	case len(parts) == 3 && parts[0] == "pulls" && parts[1] == "comments" && r.Method == http.MethodPatch:
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		l := f.lines[id]
		l.Body, l.Updated = str("body"), f.tick()
		f.issues[l.Issue].Updated = l.Updated
		f.writes++
		out = f.lineJSON(l)
	case parts[0] == "issues" && len(parts) == 1 && r.Method == http.MethodPost:
		i := &fakeIssue{Number: len(f.issues) + 1, Title: str("title"), Body: str("body"), State: "open", User: me, Created: f.tick()}
		i.Updated = i.Created
		f.issues[i.Number] = i
		f.writes++
		out, status = f.issueJSON(i), http.StatusCreated
	case parts[0] == "pulls" && len(parts) == 1 && r.Method == http.MethodPost:
		i := &fakeIssue{Number: len(f.issues) + 1, Title: str("title"), Body: str("body"), State: "open", User: me, Created: f.tick(), Head: str("head"), Base: str("base")}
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
		case len(parts) == 2 && parts[0] == "issues":
			out = f.issueJSON(i)
		case parts[0] == "pulls" && sub == "merge":
			f.t.Errorf("the old merge call was used for #%d", number)
			status = http.StatusNotFound
		case parts[0] == "pulls" && sub == "merge-async" && r.Method == http.MethodPut:
			f.writes++
			f.posts = append(f.posts, "merge-async "+strconv.Itoa(number))
			switch {
			case i.State != "open" || i.Draft || str("sha") != i.HeadSHA:
				fail(http.StatusUnprocessableEntity, "Pull request is not mergeable")
			case f.refuse != "":
				fail(http.StatusBadRequest, f.refuse)
			case slices.ContainsFunc(slices.Collect(maps.Values(f.merges)), func(m *fakeMerge) bool { return m.Number == number && m.State == "pending" }):
				fail(http.StatusConflict, "A merge is already in progress")
			default:
				uuid := fmt.Sprintf("merge-%d", len(f.merges)+1)
				f.merges[uuid] = &fakeMerge{Number: number, Method: str("merge_method"), User: me, State: "pending"}
				out, status = map[string]any{"status": "pending", "details": map[string]any{"uuid": uuid}}, http.StatusAccepted
			}
		case parts[0] == "pulls" && sub == "merge-async":
			merge := f.merges[parts[3]]
			if merge == nil {
				status = http.StatusNotFound
				break
			}
			if merge.State == "pending" {
				status = http.StatusAccepted
			}
			out = map[string]any{"status": merge.State, "details": map[string]any{"uuid": parts[3], "sha": merge.SHA, "message": f.refuse}}
		case len(parts) == 2 && parts[0] == "pulls":
			out = f.pullJSON(i)
		case parts[0] == "issues" && sub == "comments" && r.Method == http.MethodGet:
			found := []any{}
			for id := int64(1000); id <= f.nextID; id++ {
				if n := f.notes[id]; n != nil && n.Issue == number && !n.Updated.Before(since(r)) {
					found = append(found, f.noteJSON(n))
				}
			}
			out = f.page(w, r, found)
		case parts[0] == "issues" && sub == "comments" && r.Method == http.MethodPost:
			out, status = f.noteJSON(f.addNote(number, str("body"), me)), http.StatusCreated
			f.writes++
		case parts[0] == "pulls" && sub == "reviews" && r.Method == http.MethodGet:
			out = f.page(w, r, list(f.reviews[number]))
		case parts[0] == "pulls" && sub == "reviews" && r.Method == http.MethodPost:
			f.nextID++
			rv := &fakeReview{ID: f.nextID, State: map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}[str("event")], Body: str("body"), User: me, Submit: stamp(f.tick()), CommitID: cmp.Or(str("commit_id"), i.HeadSHA)}
			if rv.State != "COMMENTED" && me.ID == i.User.ID {
				fail(http.StatusUnprocessableEntity, "Can not approve your own pull request")
				break
			}
			drafts, _ := body["comments"].([]any)
			for _, draft := range drafts {
				d, _ := draft.(map[string]any)
				path, _ := d["path"].(string)
				text, _ := d["body"].(string)
				line, _ := d["line"].(float64)
				f.addLine(&fakeLine{Issue: number, Path: path, Line: int(line), Body: text, User: me})
			}
			i.Requested = slices.DeleteFunc(i.Requested, func(u fakeUser) bool { return u.ID == me.ID })
			f.reviews[number] = append(f.reviews[number], rv)
			i.Updated = f.clock
			f.writes++
			out, status = rv, http.StatusOK
		case parts[0] == "pulls" && sub == "comments" && r.Method == http.MethodGet:
			found := []any{}
			for _, id := range slices.Sorted(maps.Keys(f.lines)) {
				if l := f.lines[id]; l.Issue == number && !l.Updated.Before(since(r)) {
					found = append(found, f.lineJSON(l))
				}
			}
			out = f.page(w, r, found)
		case parts[0] == "pulls" && sub == "comments" && r.Method == http.MethodPost:
			replyTo, _ := body["in_reply_to"].(float64)
			root := f.lines[int64(replyTo)]
			out, status = f.lineJSON(f.addLine(&fakeLine{Issue: number, Path: root.Path, Line: root.Line, Body: str("body"), User: me, ReplyTo: root.ID})), http.StatusCreated
			f.writes++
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

func (f *fakeGitHub) addLine(l *fakeLine) *fakeLine {
	f.nextID++
	l.ID, l.Created = f.nextID, f.tick()
	l.Updated = l.Created
	f.lines[l.ID] = l
	f.issues[l.Issue].Updated = l.Updated
	return l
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
