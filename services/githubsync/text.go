// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/util"
)

// ProductName is how text written to GitHub names this side
const ProductName = "Cearta"

// a trailing hidden marker names the item here that a GitHub item was written from, so a retry after a crash
// finds it instead of writing it twice, and an import recognises it instead of copying it back
var markerPattern = regexp.MustCompile(`\n*(?:<sub>[^\n]*</sub>\n)?<!-- cearta-sync ([a-z0-9]+) ([a-z]+) ([0-9]+) -->\s*$`)

func withMarker(ctx context.Context, s *repo_model.GitHubSync, kind string, localID int64, body, attribution string) (string, error) {
	body, err := quietMentions(ctx, body)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(body)
	b.WriteString("\n\n")
	if attribution != "" {
		b.WriteString("<sub>" + attribution + "</sub>\n")
	}
	fmt.Fprintf(&b, "<!-- cearta-sync %s %s %d -->", s.Marker, kind, localID)
	return b.String(), nil
}

// a word joiner can't be seen and keeps GitHub from reading a mention
const quietAt = "@\u2060"

// code comes first, it is copied out and never mentions anybody
var mentionPattern = regexp.MustCompile("(?s:```.*?(?:```|$))|`[^`\n]+`|(?:^|[^\\w/])@[A-Za-z0-9][\\w.-]*")

// quietMentions keeps the name of a person here from notifying whoever has that name on GitHub.
// Any other name can only be meant for GitHub.
func quietMentions(ctx context.Context, body string) (string, error) {
	var names []string
	nameIn := func(match string) string {
		if at := strings.IndexByte(match, '@'); match[0] != '`' && at >= 0 {
			return strings.ToLower(strings.TrimRight(match[at+1:], ".-_"))
		}
		return ""
	}
	for _, match := range mentionPattern.FindAllString(body, -1) {
		if name := nameIn(match); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return body, nil
	}
	var people []*user_model.User
	if err := db.GetEngine(ctx).In("lower_name", names).Cols("id", "lower_name").Find(&people); err != nil {
		return "", fmt.Errorf("quietMentions: %w", err)
	}
	quiet := container.Set[string]{}
	for _, person := range people {
		account, err := repo_model.GetGitHubAccount(ctx, person.ID)
		if err != nil {
			return "", fmt.Errorf("quietMentions: %w", err)
		}
		if account == nil || !strings.EqualFold(account.Login, person.LowerName) {
			quiet.Add(person.LowerName)
		}
	}
	return mentionPattern.ReplaceAllStringFunc(body, func(match string) string {
		if quiet.Contains(nameIn(match)) {
			return strings.Replace(match, "@", quietAt, 1)
		}
		return match
	}), nil
}

// splitMarker returns the text without the marker, and the local item it names when it is this repository's
func splitMarker(s *repo_model.GitHubSync, body string) (text, kind string, localID int64) {
	body = strings.ReplaceAll(body, quietAt, "@")
	m := markerPattern.FindStringSubmatchIndex(body)
	if m == nil {
		return body, "", 0
	}
	text = body[:m[0]]
	if body[m[2]:m[3]] != s.Marker {
		return text, "", 0
	}
	localID, _ = strconv.ParseInt(body[m[6]:m[7]], 10, 64)
	return text, body[m[4]:m[5]], localID
}

// contentHash is what both sides agreed on last, so an echo of our own write changes nothing
func contentHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(strings.TrimSpace(strings.ReplaceAll(p, "\r\n", "\n"))))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// issueText is what both sides can change on an issue
type issueText struct {
	title, body string
	closed      bool
}

func textOf(issue *issues_model.Issue) issueText {
	return issueText{title: issue.Title, body: issue.Content, closed: issue.IsClosed}
}

// issueHashes keeps the parts of an issue apart, so a change to one never takes an older version of the others with it
type issueHashes struct{ title, body, state string }

func (t issueText) hashes() issueHashes {
	return issueHashes{contentHash(t.title)[:20], contentHash(t.body)[:40], util.Iif(t.closed, "c", "o")}
}

func (t issueText) hash() string {
	h := t.hashes()
	return h.title + "." + h.body + "." + h.state
}

// matches also accepts the single hash over everything that was stored before
func (t issueText) matches(stored string) bool {
	return stored == t.hash() || stored == contentHash(t.title, t.body, strconv.FormatBool(t.closed))
}

// agreedHashes is what both sides last had in common. When only the old single hash is known and neither side matches it,
// both count as changed.
func agreedHashes(stored string, here, there issueText) issueHashes {
	if parts := strings.Split(stored, "."); len(parts) == 3 {
		return issueHashes{parts[0], parts[1], parts[2]}
	}
	if here.matches(stored) {
		return here.hashes()
	} else if there.matches(stored) {
		return there.hashes()
	}
	return issueHashes{}
}
