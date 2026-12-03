// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package secretscan finds credentials with a recognisable format, the kind push protection can block
// without false positives. Generic high-entropy strings are deliberately not matched
package secretscan

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/encoding/unicode"
)

type pattern struct {
	name string
	// every match contains one of these, so the regexp only runs on lines that do
	markers []string
	re      *regexp.Regexp
}

func (p pattern) find(line string) string {
	if len(p.markers) > 0 && !slices.ContainsFunc(p.markers, func(marker string) bool { return strings.Contains(line, marker) }) {
		return ""
	}
	return p.re.FindString(line)
}

var patterns = []pattern{
	{"Branchroom access token", []string{"brpat_"}, regexp.MustCompile(`\bbrpat_[0-9a-f]{40}\b`)},
	{"AWS access key", []string{"AKIA", "ASIA"}, regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"GitHub token", []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}, regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`)},
	{"GitHub token", []string{"github_pat_"}, regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{60,}\b`)},
	{"GitLab token", []string{"glpat-"}, regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`)},
	{"Slack token", []string{"xox"}, regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}\b`)},
	{"Stripe live key", []string{"k_live_"}, regexp.MustCompile(`\b[rs]k_live_[A-Za-z0-9]{20,}\b`)},
	{"Google API key", []string{"AIza"}, regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"OpenAI API key", []string{"sk-"}, regexp.MustCompile(`\bsk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`)},
	{"Anthropic API key", []string{"sk-ant-"}, regexp.MustCompile(`\bsk-ant-(?:api|admin)\d{2}-[A-Za-z0-9_-]{20,}`)},
	{"npm token", []string{"npm_"}, regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`)},
	{"private key", []string{"PRIVATE KEY"}, regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----`)},
}

// Scanner adds site-defined patterns to the built-in vendor patterns.
// The zero value uses only the built-in patterns.
type Scanner struct {
	custom []pattern
}

// NewScanner compiles all patterns before returning a scanner.
func NewScanner(custom map[string]string) (*Scanner, error) {
	names := make([]string, 0, len(custom))
	for name := range custom {
		names = append(names, name)
	}
	slices.Sort(names)
	scanner := &Scanner{}
	for _, name := range names {
		re, err := regexp.Compile(custom[name])
		if err != nil {
			return nil, fmt.Errorf("NewScanner: invalid pattern %q", name)
		}
		if re.MatchString("") {
			return nil, fmt.Errorf("NewScanner: pattern %q matches empty text", name)
		}
		var markers []string
		if prefix, _ := re.LiteralPrefix(); prefix != "" {
			markers = []string{prefix}
		}
		scanner.custom = append(scanner.custom, pattern{name: name, markers: markers, re: re})
	}
	return scanner, nil
}

// documentation examples, such as AWS's AKIAIOSFODNN7EXAMPLE, are not secrets
var placeholder = regexp.MustCompile(`(?i)example|x{8,}|0{16,}`)

// Finding is one credential added by a commit
type Finding struct {
	Commit string
	Path   string
	Kind   string
	// Redacted keeps only the first characters of the match, safe to print back to the pusher
	Redacted string
}

// Line returns what the line looks like it holds, or "" when nothing
func Line(line string) (kind, match string) {
	return new(Scanner).Line(line)
}

// Line checks built-in and site-defined patterns using the same exclusions.
func (s *Scanner) Line(line string) (kind, match string) {
	for _, group := range [][]pattern{patterns, s.custom} {
		for _, p := range group {
			if m := p.find(line); m != "" && !placeholder.MatchString(m) {
				return p.name, m
			}
		}
	}
	return "", ""
}

func redact(s string) string {
	const keep = 8
	if len(s) <= keep {
		return strings.Repeat("*", len(s))
	}
	return s[:keep] + strings.Repeat("*", 8)
}

// Patch scans `git log -p --format=commit:%H` output and returns at most limit findings,
// checking only the lines the commits add
func Patch(r io.Reader, limit int) ([]Finding, error) {
	return new(Scanner).Patch(r, limit)
}

// Patch scans added lines with the scanner's built-in and custom patterns.
func (s *Scanner) Patch(r io.Reader, limit int) ([]Finding, error) {
	return s.PatchWithBlobs(r, limit, nil)
}

// PatchWithBlobs also scans BOM-marked UTF-16 blobs from binary patches with --full-index.
// On an error it still returns the findings made before it.
func (s *Scanner) PatchWithBlobs(r io.Reader, limit int, readBlob func(string) ([]byte, error)) ([]Finding, error) {
	var findings []Finding
	var commit, path, renameTo, beforeOIDs, afterOID, addedPrefix string
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			return findings, readErr
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		switch {
		case strings.HasPrefix(line, "commit:"):
			commit = strings.TrimPrefix(line, "commit:")
			addedPrefix = ""
		case strings.HasPrefix(line, "diff --git "):
			path, renameTo, beforeOIDs, afterOID, addedPrefix = "", "", "", "", ""
		case strings.HasPrefix(line, "diff --combined "):
			path = unquotePatchPath(strings.TrimPrefix(line, "diff --combined "))
			renameTo, beforeOIDs, afterOID, addedPrefix = "", "", "", ""
		case strings.HasPrefix(line, "@@"):
			columns, _, _ := strings.Cut(line, " ")
			addedPrefix = strings.Repeat("+", len(columns)-1)
		case addedPrefix != "":
			if added, ok := strings.CutPrefix(line, addedPrefix); ok {
				if kind, match := s.Line(added); kind != "" {
					findings = append(findings, Finding{Commit: commit, Path: path, Kind: kind, Redacted: redact(match)})
				}
			}
		case strings.HasPrefix(line, "rename to "), strings.HasPrefix(line, "copy to "):
			_, renameTo, _ = strings.Cut(line, " to ")
		case strings.HasPrefix(line, "index "):
			oids, _, _ := strings.Cut(strings.TrimPrefix(line, "index "), " ")
			beforeOIDs, afterOID, _ = strings.Cut(oids, "..")
		case readBlob != nil && strings.HasPrefix(line, "Binary files") && strings.HasSuffix(line, " differ"):
			if line != "Binary files differ" {
				path = binaryPatchPath(line, renameTo)
			}
			if path != "" && afterOID != "" && strings.Trim(afterOID, "0") != "" {
				added, err := s.scanUTF16Change(path, commit, beforeOIDs, afterOID, limit-len(findings), readBlob)
				findings = append(findings, added...)
				if err != nil {
					return findings, err
				}
			}
		case strings.HasPrefix(line, "+++ "):
			path = strings.TrimPrefix(unquotePatchPath(strings.TrimPrefix(line, "+++ ")), "b/")
		}
		if len(findings) >= limit || readErr == io.EOF {
			return findings, nil
		}
	}
}

func binaryPatchPath(line, renameTo string) string {
	if renameTo != "" {
		return unquotePatchPath(renameTo)
	}
	paths := strings.TrimSuffix(strings.TrimPrefix(line, "Binary files "), " differ")
	if path, ok := strings.CutPrefix(paths, "/dev/null and "); ok {
		return strings.TrimPrefix(unquotePatchPath(path), "b/")
	}
	// an in-place change prints the same path twice, even if the name contains " and "
	separation := (len(paths) - len(" and ")) / 2
	if separation >= 0 {
		if path, ok := strings.CutPrefix(paths[separation:], " and "); ok {
			path, _ = strings.CutPrefix(unquotePatchPath(path), "b/")
			return path
		}
	}
	return ""
}

func unquotePatchPath(path string) string {
	if strings.HasPrefix(path, "\"") {
		if decoded, err := strconv.Unquote(path); err == nil {
			return decoded
		}
	}
	return path
}

func scanBlobUTF16(blob []byte) string {
	if len(blob) == 0 {
		return ""
	}
	text, err := unicode.UTF16(unicode.LittleEndian, unicode.ExpectBOM).NewDecoder().Bytes(blob)
	if err != nil {
		return ""
	}
	return string(text)
}

func (s *Scanner) scanUTF16Change(path, commit, beforeOIDs, afterOID string, limit int, readBlob func(string) ([]byte, error)) ([]Finding, error) {
	after, err := readBlob(afterOID)
	if err != nil || len(after) == 0 {
		return nil, err
	}
	previous := make(map[string]int)
	for beforeOID := range strings.SplitSeq(beforeOIDs, ",") {
		if strings.Trim(beforeOID, "0") == "" {
			continue
		}
		before, err := readBlob(beforeOID)
		if err != nil {
			return nil, err
		}
		parent := make(map[string]int)
		for line := range strings.SplitSeq(scanBlobUTF16(before), "\n") {
			line = strings.TrimSuffix(line, "\r")
			if _, match := s.Line(line); match != "" {
				parent[line]++
				previous[line] = max(previous[line], parent[line])
			}
		}
	}

	var findings []Finding
	for line := range strings.SplitSeq(scanBlobUTF16(after), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if previous[line] > 0 {
			previous[line]--
			continue
		}
		if kind, match := s.Line(line); kind != "" {
			findings = append(findings, Finding{Commit: commit, Path: path, Kind: kind, Redacted: redact(match)})
			if len(findings) >= limit {
				break
			}
		}
	}
	return findings, nil
}
