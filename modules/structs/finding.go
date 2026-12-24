// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// FindingSeverity says how bad a finding is
// swagger:enum FindingSeverity
type FindingSeverity string

const (
	FindingSeverityError   FindingSeverity = "error"
	FindingSeverityWarning FindingSeverity = "warning"
	FindingSeverityNote    FindingSeverity = "note"
)

// FindingState says whether a finding still counts
// swagger:enum FindingState
type FindingState string

const (
	FindingStateOpen      FindingState = "open"
	FindingStateDismissed FindingState = "dismissed"
)

// Finding is a problem a bot or scanner reported on a line, a file or the whole change
// swagger:model
type Finding struct {
	ID int64 `json:"id"`
	// the bot or tool that found it
	Source   string          `json:"source"`
	State    FindingState    `json:"state"`
	Severity FindingSeverity `json:"severity"`
	Rule     string          `json:"rule"`
	Message  string          `json:"message"`
	// empty when the finding belongs to no file
	Path string `json:"path"`
	// 0 for the whole file
	Line    int `json:"line"`
	EndLine int `json:"end_line"`
	// the commit of the latest report
	CommitSHA string `json:"commit_sha"`
	// the target branch of the pull request has it too
	OnTargetBranch bool  `json:"on_target_branch"`
	Reporter       *User `json:"reporter"`
	DismissedBy    *User `json:"dismissed_by"`
	// swagger:strfmt date-time
	Created time.Time `json:"created_at"`
}

// ReportedFinding is one problem in a report
type ReportedFinding struct {
	Path     string          `json:"path"`
	Line     int             `json:"line"`
	EndLine  int             `json:"end_line"`
	Severity FindingSeverity `json:"severity"`
	Rule     string          `json:"rule"`
	Message  string          `json:"message"`
	// your own ID for the finding. Without one it is recognised by its rule, file and line text
	Fingerprint string `json:"fingerprint"`
}

// ReplaceFindingsOption is everything one source found, it replaces that source's previous report
type ReplaceFindingsOption struct {
	// name of the bot or tool, also used for the check scan/<source>
	// required: true
	Source string `json:"source" binding:"Required"`
	// the commit that was looked at
	// required: true
	CommitSHA string `json:"commit_sha" binding:"Required"`
	// required: true
	Findings []ReportedFinding `json:"findings" binding:"Required"`
}

// EditFindingOption dismisses a finding as a false alarm or opens it again
type EditFindingOption struct {
	// required: true
	State FindingState `json:"state" binding:"Required;In(open,dismissed)"`
}

// UploadSARIFOption uploads a SARIF 2.1.0 file
type UploadSARIFOption struct {
	// required: true
	CommitSHA string `json:"commit_sha" binding:"Required"`
	// refs/heads/<branch>, refs/tags/<tag> or refs/pull/<number>/head
	// required: true
	Ref string `json:"ref" binding:"Required"`
	// the file, compressed with gzip and encoded as base64
	// required: true
	SARIF string `json:"sarif" binding:"Required"`
	// where the tool saw the repository, like file:///home/runner/work/repo
	CheckoutURI string `json:"checkout_uri"`
}

// UploadSARIFActionOption is the form github/codeql-action sends
type UploadSARIFActionOption struct {
	CommitOID   string `json:"commit_oid" binding:"Required"`
	Ref         string `json:"ref" binding:"Required"`
	SARIF       string `json:"sarif" binding:"Required"`
	CheckoutURI string `json:"checkout_uri"`
}

// SARIFUpload points at an upload
type SARIFUpload struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// SARIFUploadStatus says how an upload went. Files are read during the upload, so a known one is always complete
type SARIFUploadStatus struct {
	ProcessingStatus string   `json:"processing_status"`
	Errors           []string `json:"errors"`
}
