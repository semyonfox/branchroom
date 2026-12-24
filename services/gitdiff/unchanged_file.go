// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package gitdiff

import (
	"context"
	"fmt"
	"strings"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/attribute"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
)

// ErrFileNotShown means a file is binary or too large to show line by line
var ErrFileNotShown = util.NewInvalidArgumentErrorf("file is binary or too large")

// GetUnchangedFile returns a diff with one file whose lines are all context, so the usual comment threads work on it
func GetUnchangedFile(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, treePath string) (*Diff, error) {
	entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, treePath)
	if err != nil {
		return nil, err
	}
	if entry.IsDir() || entry.IsSubModule() {
		return nil, git.ErrNotExist{ID: commit.ID.String(), RelPath: treePath}
	}
	blob := entry.Blob(gitRepo)
	if blob.Size(ctx) > MaxFullFileHighlightSizeLimit {
		return nil, ErrFileNotShown
	}
	content, err := blob.GetBlobBytes(ctx, MaxFullFileHighlightSizeLimit)
	if err != nil {
		return nil, fmt.Errorf("GetUnchangedFile: %w", err)
	}
	if !typesniffer.DetectContentType(content).IsText() {
		return nil, ErrFileNotShown
	}
	file := &DiffFile{
		Name: treePath, OldName: treePath, NameHash: git.HashFilePathForWebUI(treePath),
		Type: DiffFileChange,
	}
	if attrs, err := attribute.CheckAttributes(ctx, gitRepo, commit.ID.String(), attribute.CheckAttributeOpts{
		Filenames: []string{treePath}, Attributes: []string{attribute.LinguistLanguage, attribute.GitlabLanguage},
	}); err == nil && attrs[treePath] != nil {
		file.language.value = attrs[treePath].GetLanguage().Value()
	}
	section := newDiffSectionForDiffFile(file)
	section.FileName = treePath
	text := strings.TrimSuffix(string(content), "\n")
	for i, line := range strings.Split(text, "\n") {
		section.Lines = append(section.Lines, &DiffLine{LeftIdx: i + 1, RightIdx: i + 1, Type: DiffLinePlain, Content: " " + line})
	}
	file.Sections = []*DiffSection{section}
	file.highlightedRightLines.value = highlightCodeLinesForDiffFile(file, false /* right */, content)
	return &Diff{Files: []*DiffFile{file}}, nil
}
