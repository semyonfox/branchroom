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

	"github.com/bluekeyes/go-gitdiff/gitdiff"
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

type Finding struct {
	Commit string
	Path   string
	Kind   string
	// Redacted keeps only the first characters of the match, safe to print back to the pusher
	Redacted string
}

func Line(line string) (kind, match string) {
	return new(Scanner).Line(line)
}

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
	var commit string
	var patch strings.Builder
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			findings, _ = s.scanCommit(findings, commit, patch.String(), limit, readBlob)
			return findings, readErr
		}
		next, isCommit := strings.CutPrefix(line, "commit:")
		if isCommit || readErr == io.EOF {
			if !isCommit {
				patch.WriteString(line)
			}
			var err error
			findings, err = s.scanCommit(findings, commit, patch.String(), limit, readBlob)
			if err != nil || len(findings) >= limit || readErr == io.EOF {
				return findings, err
			}
			commit = strings.TrimSpace(next)
			patch.Reset()
			continue
		}
		patch.WriteString(line)
	}
}

// gitdiff parses one patch at a time and silently skips combined diffs, so merges keep their own loop
func (s *Scanner) scanCommit(findings []Finding, commit, patch string, limit int, readBlob func(string) ([]byte, error)) ([]Finding, error) {
	if strings.Contains(patch, "\ndiff --combined ") || strings.HasPrefix(patch, "diff --combined ") {
		return s.scanCombined(findings, commit, patch, limit, readBlob)
	}
	files, _, parseErr := gitdiff.Parse(strings.NewReader(patch))
	if parseErr != nil {
		parseErr = fmt.Errorf("scanCommit: %w", parseErr)
	}
	for _, file := range files {
		for _, fragment := range file.TextFragments {
			for _, line := range fragment.Lines {
				if line.Op != gitdiff.OpAdd {
					continue
				}
				if kind, match := s.Line(strings.TrimSuffix(strings.TrimSuffix(line.Line, "\n"), "\r")); kind != "" {
					findings = append(findings, Finding{Commit: commit, Path: file.NewName, Kind: kind, Redacted: redact(match)})
					if len(findings) >= limit {
						return findings, nil
					}
				}
			}
		}
		if readBlob != nil && file.IsBinary && !file.IsDelete && strings.Trim(file.NewOIDPrefix, "0") != "" {
			added, err := s.scanUTF16Change(file.NewName, commit, file.OldOIDPrefix, file.NewOIDPrefix, limit-len(findings), readBlob)
			findings = append(findings, added...)
			if err != nil || len(findings) >= limit {
				return findings, err
			}
		}
	}
	return findings, parseErr
}

func (s *Scanner) scanCombined(findings []Finding, commit, patch string, limit int, readBlob func(string) ([]byte, error)) ([]Finding, error) {
	var path, beforeOIDs, afterOID, addedPrefix string
	for line := range strings.SplitSeq(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.HasPrefix(line, "diff --combined "):
			path = unquotePatchPath(strings.TrimPrefix(line, "diff --combined "))
			beforeOIDs, afterOID, addedPrefix = "", "", ""
		case strings.HasPrefix(line, "@@"):
			columns, _, _ := strings.Cut(line, " ")
			addedPrefix = strings.Repeat("+", len(columns)-1)
		case addedPrefix != "":
			if added, ok := strings.CutPrefix(line, addedPrefix); ok {
				if kind, match := s.Line(added); kind != "" {
					findings = append(findings, Finding{Commit: commit, Path: path, Kind: kind, Redacted: redact(match)})
				}
			}
		case strings.HasPrefix(line, "index "):
			oids, _, _ := strings.Cut(strings.TrimPrefix(line, "index "), " ")
			beforeOIDs, afterOID, _ = strings.Cut(oids, "..")
		case readBlob != nil && line == "Binary files differ" && strings.Trim(afterOID, "0") != "":
			added, err := s.scanUTF16Change(path, commit, beforeOIDs, afterOID, limit-len(findings), readBlob)
			findings = append(findings, added...)
			if err != nil {
				return findings, err
			}
		}
		if len(findings) >= limit {
			return findings, nil
		}
	}
	return findings, nil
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
