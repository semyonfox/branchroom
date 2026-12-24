// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package findings

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
)

const (
	MaxSARIFUpload = 10 * 1024 * 1024 // compressed, the same as GitHub
	maxSARIFBytes  = 64 * 1024 * 1024
	maxSARIFRuns   = 20
)

type sarifLog struct {
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool struct {
		Driver     sarifTool   `json:"driver"`
		Extensions []sarifTool `json:"extensions"`
	} `json:"tool"`
	AutomationDetails struct {
		ID string `json:"id"`
	} `json:"automationDetails"`
	OriginalURIBaseIDs map[string]sarifArtifact `json:"originalUriBaseIds"`
	Artifacts          []struct {
		Location sarifArtifact `json:"location"`
	} `json:"artifacts"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Name  string      `json:"name"`
	Rules []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID                   string                  `json:"id"`
	ShortDescription     sarifMessage            `json:"shortDescription"`
	MessageStrings       map[string]sarifMessage `json:"messageStrings"`
	DefaultConfiguration struct {
		Level string `json:"level"`
	} `json:"defaultConfiguration"`
	Properties struct {
		SecuritySeverity json.Value `json:"security-severity"` // a string on GitHub, a number from some tools
	} `json:"properties"`
}

type sarifMessage struct {
	Text      string   `json:"text"`
	ID        string   `json:"id"`
	Arguments []string `json:"arguments"`
}

type sarifArtifact struct {
	URI       string `json:"uri"`
	URIBaseID string `json:"uriBaseId"`
	Index     *int   `json:"index"`
}

type sarifResult struct {
	RuleID    string `json:"ruleId"`
	RuleIndex *int   `json:"ruleIndex"`
	Rule      struct {
		ID            string `json:"id"`
		Index         *int   `json:"index"`
		ToolComponent struct {
			Index *int `json:"index"`
		} `json:"toolComponent"`
	} `json:"rule"`
	Kind          string       `json:"kind"`
	Level         string       `json:"level"`
	BaselineState string       `json:"baselineState"`
	Message       sarifMessage `json:"message"`
	Locations     []struct {
		PhysicalLocation struct {
			ArtifactLocation sarifArtifact `json:"artifactLocation"`
			Region           struct {
				StartLine int `json:"startLine"`
				EndLine   int `json:"endLine"`
			} `json:"region"`
		} `json:"physicalLocation"`
	} `json:"locations"`
	Suppressions []struct {
		Status string `json:"status"`
	} `json:"suppressions"`
}

// DecodeSARIF unpacks the gzip and base64 form GitHub's API takes
func DecodeSARIF(encoded string) ([]byte, error) {
	reader, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)))
	if err != nil {
		return nil, refuse("sarif must be a gzip file encoded as base64")
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxSARIFBytes+1))
	if err != nil {
		return nil, refuse("sarif must be a gzip file encoded as base64")
	}
	if len(data) > maxSARIFBytes {
		return nil, util.ErrorWrap(util.ErrContentTooLarge, "the unpacked SARIF file is larger than %d MiB", maxSARIFBytes/1024/1024)
	}
	return data, nil
}

// ParseSARIF returns one report per tool and category. checkoutURI is where the tool saw the repository, for absolute paths.
func ParseSARIF(data []byte, ref, headSHA, checkoutURI string) ([]*Report, error) {
	var log sarifLog
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &log); err != nil {
		return nil, refuse("the SARIF file is not valid JSON")
	}
	if !strings.HasPrefix(log.Version, "2.1.") {
		return nil, refuse("only SARIF 2.1.0 is supported")
	}
	if len(log.Runs) == 0 || len(log.Runs) > maxSARIFRuns {
		return nil, refuse("a SARIF file must have 1 to %d runs", maxSARIFRuns)
	}
	var reports []*Report
	byKey := make(map[string]*Report)
	total := 0
	for i := range log.Runs {
		run := &log.Runs[i]
		key := run.Tool.Driver.Name + "\x00" + run.AutomationDetails.ID
		report := byKey[key]
		if report == nil {
			report = &Report{Ref: ref, HeadSHA: headSHA, Source: run.Tool.Driver.Name, Category: run.AutomationDetails.ID}
			byKey[key] = report
			reports = append(reports, report)
		}
		for j := range run.Results {
			if f := run.finding(&run.Results[j], checkoutURI); f != nil {
				report.Findings = append(report.Findings, f)
				total++
			}
		}
		if total > MaxFindings {
			return nil, refuse("a SARIF file can hold at most %d results", MaxFindings)
		}
	}
	for _, report := range reports {
		if err := report.normalize(); err != nil {
			return nil, err
		}
	}
	return reports, nil
}

func at[T any](list []T, index *int) *T {
	if index == nil || *index < 0 || *index >= len(list) {
		return nil
	}
	return &list[*index]
}

func (run *sarifRun) rule(r *sarifResult) *sarifRule {
	rules := run.Tool.Driver.Rules
	if component := at(run.Tool.Extensions, r.Rule.ToolComponent.Index); component != nil {
		rules = component.Rules
	}
	index := r.RuleIndex
	if index == nil {
		index = r.Rule.Index
	}
	if rule := at(rules, index); rule != nil {
		return rule
	}
	for i := range rules {
		if id := util.IfZero(r.RuleID, r.Rule.ID); id != "" && rules[i].ID == id {
			return &rules[i]
		}
	}
	return new(sarifRule)
}

// finding returns nil for a result that reports no problem
func (run *sarifRun) finding(r *sarifResult, checkoutURI string) *Reported {
	switch r.Kind {
	case "pass", "notApplicable", "informational", "open":
		return nil
	}
	if r.BaselineState == "absent" {
		return nil
	}
	for _, s := range r.Suppressions {
		if s.Status == "" || s.Status == "accepted" {
			return nil
		}
	}
	rule := run.rule(r)
	f := &Reported{Rule: util.IfZero(util.IfZero(r.RuleID, r.Rule.ID), rule.ID), Severity: severity(r, rule)}
	message := r.Message
	if message.Text == "" {
		message.Text = rule.MessageStrings[message.ID].Text
	}
	f.Message = message.plain()
	if f.Message == "" {
		f.Message = rule.ShortDescription.plain()
	}
	if len(r.Locations) > 0 {
		where := r.Locations[0].PhysicalLocation
		f.Path = run.path(where.ArtifactLocation, checkoutURI)
		f.Line, f.EndLine = where.Region.StartLine, where.Region.EndLine
	}
	return f
}

func severity(r *sarifResult, rule *sarifRule) branchroom_model.FindingSeverity {
	// GitHub fails its check on a high security score even when the level is only a warning
	if score, err := strconv.ParseFloat(strings.Trim(string(rule.Properties.SecuritySeverity), `"`), 64); err == nil && score >= 7 {
		return branchroom_model.FindingError
	}
	switch util.IfZero(r.Level, rule.DefaultConfiguration.Level) {
	case "error":
		return branchroom_model.FindingError
	case "note", "none":
		return branchroom_model.FindingNote
	default:
		return branchroom_model.FindingWarning
	}
}

var (
	sarifLink        = regexp.MustCompile(`\[((?:[^\[\]\\]|\\.)*)\]\([^()\s]*\)`)
	sarifPlaceholder = regexp.MustCompile(`\{(\d+)\}`)
)

// plain fills in the arguments and drops link targets, which only mean something inside the file
func (m sarifMessage) plain() string {
	text := sarifPlaceholder.ReplaceAllStringFunc(m.Text, func(match string) string {
		n, err := strconv.Atoi(match[1 : len(match)-1])
		if err != nil || n >= len(m.Arguments) {
			return match
		}
		return m.Arguments[n]
	})
	return sarifLink.ReplaceAllString(text, "$1")
}

// path makes a location relative to the repository. What is left absolute is outside it and gets dropped later.
func (run *sarifRun) path(location sarifArtifact, checkoutURI string) string {
	if location.URI == "" {
		if artifact := at(run.Artifacts, location.Index); artifact != nil {
			location = artifact.Location
		}
	}
	full, err := filePath(location.URI)
	if err != nil {
		return ""
	}
	base, _ := filePath(run.OriginalURIBaseIDs[location.URIBaseID].URI)
	root, _ := filePath(checkoutURI)
	if !strings.HasPrefix(full, "/") {
		// a base inside the checkout is a subfolder, any other says where the tool ran and means the repository itself
		if folder, ok := strings.CutPrefix(base, strings.TrimSuffix(root, "/")+"/"); ok && root != "" && folder != "" {
			return strings.TrimSuffix(folder, "/") + "/" + full
		}
		return full
	}
	for _, prefix := range []string{root, base} {
		if relative, ok := strings.CutPrefix(full, strings.TrimSuffix(prefix, "/")+"/"); ok && prefix != "" && prefix != "/" {
			return relative
		}
	}
	return ""
}

var errNotAFile = errors.New("not a file URI")

func filePath(uri string) (string, error) {
	if strings.HasPrefix(uri, "/") {
		return url.PathUnescape(uri)
	}
	scheme, rest, ok := strings.Cut(uri, ":")
	if !ok {
		return url.PathUnescape(uri)
	}
	if !strings.EqualFold(scheme, "file") {
		return "", errNotAFile
	}
	rest = strings.TrimPrefix(rest, "//")
	if i := strings.IndexByte(rest, '/'); i > 0 {
		rest = rest[i:] // file://host/path
	}
	return url.PathUnescape(rest)
}
