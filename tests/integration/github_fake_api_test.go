// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/json"
)

func (f *fakeGitHub) api(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := "/api/v3/repos/" + f.owner + "/" + f.name
	path := r.URL.Path
	if rest, ok := strings.CutPrefix(path, "/api/v3/repositories/"+strconv.FormatInt(f.id, 10)); ok {
		path = prefix + rest
	}
	redirect := func(to string) { // GitHub asks to repeat a write as it was, and to read from the new place
		status := http.StatusMovedPermanently
		if r.Method != http.MethodGet {
			status = http.StatusTemporaryRedirect
		}
		http.Redirect(w, r, to, status)
	}
	if was := "/api/v3/repos/" + f.was; f.was != "" && (path == was || strings.HasPrefix(path, was+"/")) {
		redirect("/api/v3/repositories/" + strconv.FormatInt(f.id, 10) + strings.TrimPrefix(path, was) + "?" + r.URL.RawQuery)
		return
	}
	if f.fault != "" && path == prefix+f.fault {
		http.Error(w, http.StatusText(f.status), f.status)
		return
	}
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
	case path == "/api/v3/graphql":
		variables, _ := body["variables"].(map[string]any)
		number, _ := variables["number"].(float64)
		queued := slices.ContainsFunc(slices.Collect(maps.Values(f.merges)), func(m *fakeMerge) bool { return m.Number == int(number) && m.State == "enqueued" })
		out = map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"isInMergeQueue": queued, "state": strings.ToUpper(f.issues[int(number)].State)}}}}
	case strings.HasPrefix(path, "/api/v3/repos/"+f.owner+"/elsewhere/"): // where a transferred issue went
		f.posts = append(f.posts, r.Method+" elsewhere")
		out = f.issueJSON(&fakeIssue{Number: 9, Title: "Moved", State: "open", Created: f.clock, Updated: f.clock})
	case path == prefix && r.Method == http.MethodGet:
		out = map[string]any{"id": f.id, "name": f.name, "full_name": f.owner + "/" + f.name, "private": f.private, "archived": f.archive, "default_branch": "main", "permissions": map[string]bool{"push": true, "pull": true}}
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
			if i.Updated.After(since(r)) && f.gone[i.Number] == 0 {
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
	case parts[0] == "actions" && f.noRuns:
		fail(http.StatusForbidden, "Resource not accessible by personal access token")
	case path == prefix+"/actions/runs":
		out = map[string]any{"total_count": len(f.runs), "workflow_runs": f.page(w, r, list(f.runs))}
	case len(parts) == 4 && parts[0] == "actions" && parts[3] == "jobs":
		i := slices.IndexFunc(f.runs, func(run map[string]any) bool { return fmt.Sprint(run["id"]) == parts[2] })
		out = map[string]any{"jobs": f.runs[i]["jobs"]}
	case len(parts) == 3 && parts[0] == "commits" && parts[2] == "statuses":
		out = f.page(w, r, list(f.results[parts[1]]))
	case len(parts) == 3 && parts[0] == "commits" && parts[2] == "status":
		if f.noState {
			fail(http.StatusForbidden, "Resource not accessible by personal access token")
			break
		}
		latest, seen := []any{}, map[any]bool{}
		for _, result := range f.results[parts[1]] {
			if !seen[result["context"]] {
				latest = append(latest, result)
			}
			seen[result["context"]] = true
		}
		out = map[string]any{"state": "pending", "statuses": f.page(w, r, latest)}
	case parts[0] == "statuses" && r.Method == http.MethodPost:
		if f.revParse(parts[1]+"^{commit}") == "" {
			fail(http.StatusUnprocessableEntity, "No commit found for SHA: "+parts[1])
			break
		}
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
	case len(parts) == 3 && parts[0] == "pulls" && parts[1] == "comments":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		l := f.lines[id]
		if l == nil {
			fail(http.StatusNotFound, "Not Found")
			break
		} else if r.Method == http.MethodGet {
			out = f.lineJSON(l)
			break
		}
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
	case parts[0] == "issues" && parts[1] == "comments" && len(parts) == 3:
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		n := f.notes[id]
		if n == nil {
			fail(http.StatusNotFound, "Not Found")
			break
		} else if r.Method == http.MethodGet {
			out = f.noteJSON(n)
			break
		}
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
		if f.gone[number] == http.StatusMovedPermanently {
			redirect("/api/v3/repos/" + f.owner + "/elsewhere/issues/9")
			return
		} else if f.gone[number] != 0 {
			fail(f.gone[number], "This issue was deleted")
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
			working := ""
			for uuid, m := range f.merges {
				if m.Number == number && m.State == "pending" {
					working = uuid
				}
			}
			result := func(code int, state string, details map[string]any) {
				status, out = code, map[string]any{"status": state, "details": details}
			}
			switch {
			case !i.Merged.IsZero():
				result(http.StatusOK, "merged", map[string]any{"message": "Pull request is already merged", "sha": i.MergeSHA})
			case i.State != "open" || i.Draft:
				result(http.StatusBadRequest, "failed", map[string]any{"message": "Pull request is closed or a draft"})
			case str("sha") != i.HeadSHA:
				fail(http.StatusUnprocessableEntity, "Head branch was modified")
			case f.refuse != "":
				result(http.StatusBadRequest, "failed", map[string]any{"message": f.refuse})
			case working != "":
				result(http.StatusConflict, "pending", map[string]any{"uuid": working, "message": "A merge is already in progress"})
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
			if f.reader && me.ID == f.me.ID {
				fail(http.StatusForbidden, "Resource not accessible by personal access token")
				break
			}
			state := merge.State
			if state == "pending" {
				status = http.StatusAccepted
			} else if state == "removed" { // the request itself ended when the queue took it
				state = "enqueued"
			}
			out = map[string]any{"status": state, "details": map[string]any{"uuid": parts[3], "sha": merge.SHA, "message": f.refuse}}
		case len(parts) == 2 && parts[0] == "pulls":
			out = f.pullJSON(i)
		case parts[0] == "issues" && sub == "comments" && r.Method == http.MethodGet:
			found := []any{}
			for id := int64(1000); id <= f.nextID; id++ {
				if n := f.notes[id]; n != nil && n.Issue == number && n.Updated.After(since(r)) {
					found = append(found, f.noteJSON(n))
				}
			}
			out = f.page(w, r, found)
		case parts[0] == "issues" && sub == "comments" && r.Method == http.MethodPost:
			out, status = f.noteJSON(f.addNote(number, str("body"), me)), http.StatusCreated
			f.writes++
		case parts[0] == "pulls" && sub == "reviews" && r.Method == http.MethodGet && len(parts) == 4:
			id, _ := strconv.ParseInt(parts[3], 10, 64)
			at := slices.IndexFunc(f.reviews[number], func(rv *fakeReview) bool { return rv.ID == id })
			if at < 0 {
				status = http.StatusNotFound
				break
			}
			out = f.reviews[number][at]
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
			changed := strings.Split(f.git("diff", "--name-only", i.Base+"..."+i.HeadSHA), "\n")
			if slices.ContainsFunc(drafts, func(draft any) bool {
				d, _ := draft.(map[string]any)
				path, _ := d["path"].(string)
				return !slices.Contains(changed, path) || path == f.large
			}) {
				status, out = http.StatusUnprocessableEntity, map[string]any{"message": "Unprocessable Entity", "errors": []string{"Line could not be resolved"}}
				break
			}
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
		case parts[0] == "pulls" && sub == "reviews" && r.Method == http.MethodPut:
			id, _ := strconv.ParseInt(parts[3], 10, 64)
			rv := f.reviews[number][slices.IndexFunc(f.reviews[number], func(rv *fakeReview) bool { return rv.ID == id })]
			rv.Body, i.Updated = str("body"), f.tick()
			f.writes++
			out = rv
		case parts[0] == "pulls" && sub == "comments" && r.Method == http.MethodGet:
			found := []any{}
			for _, id := range slices.Sorted(maps.Keys(f.lines)) {
				if l := f.lines[id]; l.Issue == number && l.Updated.After(since(r)) {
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
