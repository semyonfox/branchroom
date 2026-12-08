// Copyright 2024 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGitPushOptions(t *testing.T) {
	o := GitPushOptions{}

	v := o.Bool("no-such")
	assert.False(t, v.Has())
	assert.False(t, v.Value())

	o.AddFromKeyValue("opt1=a=b")
	o.AddFromKeyValue("opt2=false")
	o.AddFromKeyValue("opt3=true")
	o.AddFromKeyValue("opt4")

	assert.Equal(t, "a=b", o["opt1"])
	assert.False(t, o.Bool("opt1").Value())
	assert.True(t, o.Bool("opt2").Has())
	assert.False(t, o.Bool("opt2").Value())
	assert.True(t, o.Bool("opt3").Value())
	assert.True(t, o.Bool("opt4").Value())
}

func TestParsePullRequestPushOptions(t *testing.T) {
	opts, warnings := ParsePullRequestPushOptions([]string{
		"merge_request.create",
		"merge_request.target=stack/base",
		"merge_request.title= Title = value ",
		"merge_request.description=",
		"merge_request.draft",
		"merge_request.label=bug",
		"merge_request.label=needs review",
		"merge_request.merge_when_pipeline_succeeds",
		"merge_request.remove_source_branch",
		"merge_request.unknown",
	})
	assert.Equal(t, PullRequestPushOptions{
		Create: true, Draft: true, AutoMerge: true, RemoveSourceBranch: true,
		Target: "stack/base", Title: new("Title = value"), Description: new(""),
		Labels: []string{"bug", "needs review"},
	}, opts)
	assert.Equal(t, []string{`unsupported push option "merge_request.unknown"`}, warnings)

	for _, invalid := range []string{"merge_request.target=", "merge_request.draft=false"} {
		opts, warnings := ParsePullRequestPushOptions([]string{"merge_request.create", "merge_request.auto_merge", invalid})
		assert.Empty(t, opts)
		assert.Len(t, warnings, 2)
	}
}
