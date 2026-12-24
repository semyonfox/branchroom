// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// long enough that a heading underlined with "=======" in the file isn't read as a marker
const conflictMarkerSize = 31

// MergeConflictStage is one version of a conflicting path, it is nil in MergeConflictFile when that version doesn't have the path.
type MergeConflictStage struct {
	Mode     EntryMode
	ObjectID string
}

type MergeConflictFile struct {
	Path               string
	Base, Ours, Theirs *MergeConflictStage
	Kinds              []string // as git names them, like "CONFLICT (contents)"
}

type MergeConflicts struct {
	TreeID     string // the merged tree, conflicting files hold markers
	Files      []*MergeConflictFile
	OtherKinds []string // conflicts which belong to no file in Files
}

// MergeTreeConflicts merges theirs into ours like "git merge" does and describes what git couldn't decide, or returns nil if there is nothing to decide.
func MergeTreeConflicts(ctx context.Context, repo RepositoryFacade, oursID, theirsID string) (*MergeConflicts, error) {
	attributes, cleanup, err := setting.AppDataTempDir("git-repo-content").CreateTempFileRandom("conflict-attributes")
	if err != nil {
		return nil, fmt.Errorf("MergeTreeConflicts: %w", err)
	}
	defer cleanup()
	if _, err := fmt.Fprintf(attributes, "* conflict-marker-size=%d\n", conflictMarkerSize); err != nil {
		return nil, fmt.Errorf("MergeTreeConflicts: %w", err)
	}
	attributesPath, err := filepath.Abs(attributes.Name())
	if err != nil {
		return nil, fmt.Errorf("MergeTreeConflicts: %w", err)
	}

	stdout, _, err := gitcmd.NewCommand("merge-tree", "--write-tree", "-z").
		AddConfig("core.attributesFile", attributesPath).
		AddConfig("merge.conflictStyle", "merge").
		AddDynamicArguments(oursID, theirsID).
		WithRepo(repo).RunStdString(ctx)
	if err == nil {
		return nil, nil //nolint:nilnil // no conflicts
	} else if !gitcmd.IsErrorExitCode(err, 1) {
		return nil, fmt.Errorf("MergeTreeConflicts: %w", err)
	}
	conflicts, parseErr := parseMergeTreeConflicts(stdout)
	if parseErr != nil {
		return nil, fmt.Errorf("MergeTreeConflicts: %w", parseErr)
	}
	return conflicts, nil
}

// https://git-scm.com/docs/git-merge-tree#OUTPUT
func parseMergeTreeConflicts(output string) (*MergeConflicts, error) {
	errOutput := errors.New("unexpected git merge-tree output")
	fields := strings.Split(output, "\x00")
	conflicts := &MergeConflicts{TreeID: fields[0]}
	files := make(map[string]*MergeConflictFile)
	pos := 1
	for ; pos < len(fields) && fields[pos] != ""; pos++ {
		info, path, ok := strings.Cut(fields[pos], "\t")
		parts := strings.Fields(info)
		if !ok || len(parts) != 3 {
			return nil, errOutput
		}
		mode, err := strconv.ParseInt(parts[0], 8, 32)
		if err != nil {
			return nil, errOutput
		}
		file := files[path]
		if file == nil {
			file = &MergeConflictFile{Path: path}
			files[path] = file
			conflicts.Files = append(conflicts.Files, file)
		}
		stage := &MergeConflictStage{Mode: EntryMode(mode), ObjectID: parts[1]}
		switch parts[2] {
		case "1":
			file.Base = stage
		case "2":
			file.Ours = stage
		case "3":
			file.Theirs = stage
		default:
			return nil, errOutput
		}
	}
	// an empty field separates files and messages, and the last one is empty or advice about submodules
	for pos++; pos < len(fields)-1; {
		numPaths, err := strconv.Atoi(fields[pos])
		if err != nil || numPaths < 0 || pos+numPaths+2 >= len(fields) {
			return nil, errOutput
		}
		paths, kind := fields[pos+1:pos+1+numPaths], fields[pos+1+numPaths]
		pos += numPaths + 3
		known := false
		for _, path := range paths {
			if file := files[path]; file != nil {
				known = true
				if !slices.Contains(file.Kinds, kind) {
					file.Kinds = append(file.Kinds, kind)
				}
			}
		}
		if !known && strings.HasPrefix(kind, "CONFLICT") {
			conflicts.OtherKinds = append(conflicts.OtherKinds, kind)
		}
	}
	return conflicts, nil
}

// ConflictSegment is either text both sides agree on, or one conflict with the lines of each side.
type ConflictSegment struct {
	Text     string `json:"text,omitempty"`
	Conflict bool   `json:"conflict,omitempty"`
	Ours     string `json:"ours,omitempty"`
	Theirs   string `json:"theirs,omitempty"`
}

// ErrAmbiguousConflict means the markers in a file can't be told apart from its text.
var ErrAmbiguousConflict = errors.New("ambiguous conflict markers")

// ParseConflictMarkers splits a file which MergeTreeConflicts merged into its segments. It returns no segment for a file without markers.
// renamed is set when git merged two different paths into this file.
func ParseConflictMarkers(content, oursID, theirsID string) (segments []ConflictSegment, renamed bool, err error) {
	// a label is the commit ID, followed by ":path" if the sides have different paths
	marker := func(line string, char byte, label string) (size int, withPath bool) {
		line = strings.TrimRight(line, "\r\n")
		for size < len(line) && line[size] == char {
			size++
		}
		rest, ok := strings.CutPrefix(line[size:], " "+label)
		if size < 7 || !ok || rest != "" && rest[0] != ':' {
			return 0, false
		}
		return size, rest != ""
	}

	const (
		inText = iota
		inOurs
		inTheirs
	)
	var text, ours, theirs strings.Builder
	state, size := inText, 0
	for line := range strings.Lines(content) {
		switch state {
		case inText:
			markerSize, withPath := marker(line, '<', oursID)
			if markerSize == 0 {
				text.WriteString(line)
				continue
			}
			if text.Len() > 0 {
				segments = append(segments, ConflictSegment{Text: text.String()})
				text.Reset()
			}
			state, size, renamed = inOurs, markerSize, renamed || withPath
		case inOurs:
			if strings.TrimRight(line, "\r\n") == strings.Repeat("=", size) {
				state = inTheirs
				continue
			}
			ours.WriteString(line)
		case inTheirs:
			if strings.TrimRight(line, "\r\n") == strings.Repeat("=", size) {
				return nil, false, ErrAmbiguousConflict
			}
			markerSize, withPath := marker(line, '>', theirsID)
			if markerSize != size {
				theirs.WriteString(line)
				continue
			}
			segments = append(segments, ConflictSegment{Conflict: true, Ours: ours.String(), Theirs: theirs.String()})
			ours.Reset()
			theirs.Reset()
			state, renamed = inText, renamed || withPath
		}
	}
	if state != inText {
		return nil, false, ErrAmbiguousConflict
	}
	if len(segments) > 0 && text.Len() > 0 {
		segments = append(segments, ConflictSegment{Text: text.String()})
	}
	return segments, renamed, nil
}

// WriteTreeWithFiles writes a copy of a tree in which the given files have new content, and returns its ID. The files must exist in the tree.
func WriteTreeWithFiles(ctx context.Context, repo *Repository, treeID string, files map[string]string) (string, error) {
	tree, err := repo.GetTree(ctx, treeID)
	if err != nil {
		return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
	}
	var indexInfo strings.Builder
	for path, content := range files {
		entry, err := tree.GetTreeEntryByPath(ctx, repo, path)
		if err != nil {
			return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
		}
		blobID, err := repo.HashObjectBytes(ctx, util.UnsafeStringToBytes(content))
		if err != nil {
			return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
		}
		fmt.Fprintf(&indexInfo, "%s %s\t%s\x00", entry.Mode(), blobID, path)
	}

	indexDir, cleanup, err := setting.AppDataTempDir("git-repo-content").MkdirTempRandom("conflict-index")
	if err != nil {
		return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
	}
	defer cleanup()
	indexPath, err := filepath.Abs(filepath.Join(indexDir, "index"))
	if err != nil {
		return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
	}
	env := append(os.Environ(), "GIT_INDEX_FILE="+indexPath)
	if err := gitcmd.NewCommand("read-tree").AddDynamicArguments(treeID).WithEnv(env).WithRepo(repo).RunWithStderr(ctx); err != nil {
		return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
	}
	if err := gitcmd.NewCommand("update-index", "-z", "--index-info").WithEnv(env).WithRepo(repo).
		WithStdinBytes([]byte(indexInfo.String())).RunWithStderr(ctx); err != nil {
		return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
	}
	stdout, _, err := gitcmd.NewCommand("write-tree").WithEnv(env).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return "", fmt.Errorf("WriteTreeWithFiles: %w", err)
	}
	return strings.TrimSpace(stdout), nil
}
