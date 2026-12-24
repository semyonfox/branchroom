// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package findings

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSARIF(t *testing.T) {
	reports, err := ParseSARIF([]byte(`{"version":"2.1.0","runs":[{
		"tool":{"driver":{"name":"Demo","rules":[
			{"id":"sql","shortDescription":{"text":"SQL injection"},"properties":{"security-severity":"8.8"}},
			{"id":"style","defaultConfiguration":{"level":"note"},"messageStrings":{"long":{"text":"Line has {0} characters"}}}]}},
		"automationDetails":{"id":"/language:go"},
		"originalUriBaseIds":{"ROOTPATH":{"uri":"file:///"},"SUB":{"uri":"file:///work/repo/api/"},"%SRCROOT%":{"uri":"file:///elsewhere/checkout/"}},
		"results":[
			{"ruleId":"sql","ruleIndex":0,"message":{"text":"Query uses [user input](1)."},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"src/a%20b.go"},"region":{"startLine":3}}}]},
			{"rule":{"index":1},"message":{"id":"long","arguments":["300"]},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"file:///work/repo/main.go"}}}]},
			{"ruleId":"docker","level":"error","message":{"text":"root user"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"Dockerfile","uriBaseId":"ROOTPATH"}}}]},
			{"ruleId":"x","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"x.go","uriBaseId":"SUB"}}}]},
			{"ruleId":"x","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"/elsewhere/checkout/y.go","uriBaseId":"%SRCROOT%"}}}]},
			{"ruleId":"x","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"file:///etc/passwd"},"region":{"startLine":1}}}]},
			{"ruleId":"x","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"../../secret"}}}]},
			{"ruleId":"x\u0000","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"caf%e9.go"},"region":{"startLine":1}}}]},
			{"ruleId":"sql","message":{"text":"hidden"},"suppressions":[{"kind":"inSource"}]},
			{"ruleId":"sql","kind":"pass","message":{"text":"hidden"}}
		]}]}`), "refs/heads/main", "sha", "file:///work/repo")
	require.NoError(t, err)
	require.Len(t, reports, 1)
	assert.Equal(t, "Demo", reports[0].Source)
	assert.Equal(t, "/language:go", reports[0].Category)
	assert.Equal(t, []*Reported{
		{Rule: "sql", Severity: "error", Message: "Query uses user input.", Path: "src/a b.go", Line: 3},
		{Rule: "style", Severity: "note", Message: "Line has 300 characters", Path: "main.go"},
		{Rule: "docker", Severity: "error", Message: "root user", Path: "Dockerfile"},
		{Rule: "x", Severity: "warning", Message: "m", Path: "api/x.go"},
		{Rule: "x", Severity: "warning", Message: "m", Path: "y.go"},
		{Rule: "x", Severity: "warning", Message: "m"},
		{Rule: "x", Severity: "warning", Message: "m"},
		{Rule: "x", Severity: "warning", Message: "m"}, // PostgreSQL and MySQL refuse NUL and Latin-1
	}, reports[0].Findings)

	for _, bad := range []string{`{`, `{"version":"2.0.0","runs":[{}]}`, `{"version":"2.1.0","runs":[]}`, `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":""}}}]}`} {
		_, err := ParseSARIF([]byte(bad), "refs/heads/main", "sha", "")
		assert.Error(t, err, bad)
	}
}
