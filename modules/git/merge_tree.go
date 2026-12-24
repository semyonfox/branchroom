// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package git

import (
	"context"
	"fmt"
	"strings"

	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/util"
)

const maxConflictedDetectFiles = 10

// MergeTree performs a merge between two commits (baseRef and headRef) with an optional merge base.
// Without a merge base, git uses all merge bases like "git merge" does, which is needed for criss-cross histories.
// It returns the resulting tree hash, a list of conflicted files (if any), and an error if the operation fails.
// If there are no conflicts, the list of conflicted files will be nil.
func MergeTree(ctx context.Context, repo RepositoryFacade, baseRef, headRef, mergeBase string) (treeID string, hasConflicts bool, conflictFiles []string, _ error) {
	cmd := gitcmd.NewCommand("merge-tree", "--write-tree", "-z", "--name-only", "--no-messages").WithRepo(repo)
	if mergeBase != "" {
		cmd.AddOptionFormat("--merge-base=%s", mergeBase)
	}
	cmd.AddDynamicArguments(baseRef, headRef)

	err := gitcmd.RunWithScannerSplit(ctx, cmd, util.BufioScannerSplit(0), func(ctx gitcmd.Context, chunk []byte) error {
		// https://git-scm.com/docs/git-merge-tree/2.38.0#OUTPUT
		// For a conflicted merge, the output is:
		// <OID of toplevel tree>NUL
		// <Conflicted file name 1>NUL
		// <Conflicted file name 2>NUL
		// ...
		line := string(chunk)
		if treeID == "" { // first line is tree ID
			treeID = line
		} else if len(conflictFiles) < maxConflictedDetectFiles {
			conflictFiles = append(conflictFiles, line)
		} else {
			return ctx.CancelPipeline(nil)
		}
		return nil
	})

	// For a successful, non-conflicted merge, the exit status is 0. When the merge has conflicts, the exit status is 1.
	// A merge can have conflicts without having individual files conflict
	// https://git-scm.com/docs/git-merge-tree/2.38.0#_mistakes_to_avoid
	hasConflicts = len(conflictFiles) > 0 || gitcmd.IsErrorExitCode(err, 1)
	if err == nil || hasConflicts {
		return treeID, hasConflicts, conflictFiles, nil
	}
	return "", false, nil, fmt.Errorf("run merge-tree failed: %w", err)
}

// IsHeadContentChanged reports whether a push changed what the head applies to the base branch, undecidable cases count as changed
func IsHeadContentChanged(ctx context.Context, repo RepositoryFacade, baseRef, oldCommitID, newCommitID string) (bool, error) {
	commitIDs := [2]string{oldCommitID, newCommitID}
	var mergeBases [2]string
	for i, commitID := range commitIDs {
		stdout, _, err := gitcmd.NewCommand("merge-base", "--all").AddDashesAndList(baseRef, commitID).WithRepo(repo).RunStdString(ctx)
		if err != nil {
			return false, fmt.Errorf("IsHeadContentChanged: %w", err)
		}
		if mergeBases[i] = strings.TrimSpace(stdout); strings.Contains(mergeBases[i], "\n") {
			return true, nil
		}
	}

	treeHash := oldCommitID
	if mergeBases[0] != mergeBases[1] {
		if err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(mergeBases[0], mergeBases[1]).WithRepo(repo).RunWithStderr(ctx); gitcmd.IsErrorExitCode(err, 1) {
			return true, nil
		} else if err != nil {
			return false, fmt.Errorf("IsHeadContentChanged: %w", err)
		}
		mergedTree, conflict, _, err := MergeTree(ctx, repo, mergeBases[1], oldCommitID, "")
		if err != nil {
			return false, fmt.Errorf("IsHeadContentChanged: %w", err)
		} else if conflict {
			return true, nil
		}
		treeHash = mergedTree
	}
	err := gitcmd.NewCommand("diff-tree", "--quiet", "--ignore-submodules=none").AddDynamicArguments(treeHash, newCommitID).WithRepo(repo).RunWithStderr(ctx) // The base branch's .gitmodules can hide submodule changes.
	switch {
	case err == nil:
		return false, nil
	case gitcmd.IsErrorExitCode(err, 1):
		return true, nil
	default:
		return false, fmt.Errorf("IsHeadContentChanged: %w", err)
	}
}
