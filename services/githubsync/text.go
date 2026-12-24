// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	repo_model "gitea.dev/models/repo"
)

// ProductName is how text written to GitHub names this side
const ProductName = "Cearta"

// a trailing hidden marker names the item here that a GitHub item was written from, so a retry after a crash
// finds it instead of writing it twice, and an import recognises it instead of copying it back
var markerPattern = regexp.MustCompile(`\n*(?:<sub>[^\n]*</sub>\n)?<!-- cearta-sync ([a-z0-9]+) ([a-z]+) ([0-9]+) -->\s*$`)

func withMarker(s *repo_model.GitHubSync, kind string, localID int64, body, attribution string) string {
	var b strings.Builder
	b.WriteString(body)
	b.WriteString("\n\n")
	if attribution != "" {
		b.WriteString("<sub>" + attribution + "</sub>\n")
	}
	fmt.Fprintf(&b, "<!-- cearta-sync %s %s %d -->", s.Marker, kind, localID)
	return b.String()
}

// splitMarker returns the text without the marker, and the local item it names when it is this repository's
func splitMarker(s *repo_model.GitHubSync, body string) (text, kind string, localID int64) {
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

func issueHash(title, body string, closed bool) string {
	return contentHash(title, body, strconv.FormatBool(closed))
}
