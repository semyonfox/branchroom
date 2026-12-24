// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/private"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

const (
	// AreaPublicRefPrefix is where a hidden repository keeps its copy of the public refs, below Gitea's hidden refs.
	AreaPublicRefPrefix = "refs/gitea/cearta-public/"
	// AreaOldPublicRefPrefix keeps commits that were public once.
	AreaOldPublicRefPrefix = "refs/gitea/cearta-old-public/"

	privateBranchPrefix = "private/"
)

// CheckPrivateBranchName keeps private/ branches in hidden repositories and everything else out of them.
// The answer for an ordinary repository is the same whether or not it has private areas.
func CheckPrivateBranchName(ctx context.Context, repo *repo_model.Repository, branch string, isNew bool) error {
	isPrivateName := branch == strings.TrimSuffix(privateBranchPrefix, "/") || strings.HasPrefix(branch, privateBranchPrefix)
	if !repo.IsPrivateArea() {
		if setting.Branchroom.PrivateAreas && isNew && isPrivateName {
			return util.NewPermissionDeniedErrorf("Branch names that start with private/ are kept for private branches, so nothing was saved. Use another name, or ask a repository admin for private access and sign in when you push.")
		}
		return nil
	}
	area, err := branchroom_model.GetAreaByHiddenRepoID(ctx, repo.ID)
	if err != nil {
		return err
	}
	if area.Kind == branchroom_model.AreaKindBranch && !strings.HasPrefix(branch, privateBranchPrefix) {
		return util.NewPermissionDeniedErrorf("Private work stays on branches that start with private/. To make it public, use Publish on the private pull request.")
	}
	return nil
}

// PublishLockKey is held while private work of the repository is being published.
func PublishLockKey(parentID int64) string {
	return "private-area-publish-" + strconv.FormatInt(parentID, 10)
}

// PublicationPushLockKey is held only while exactly this publication is being pushed.
func PublicationPushLockKey(publicationID int64) string {
	return "private-area-push-" + strconv.FormatInt(publicationID, 10)
}

// PublicationInFlight returns the publication that doerID is pushing to branch right now, nil otherwise.
// A crash can leave a claim behind, which must not work as a pass for a later push.
func PublicationInFlight(ctx context.Context, repoID, doerID int64, branch, commitID string) (*branchroom_model.AreaPublication, error) {
	publication, err := branchroom_model.GetAreaPublicationInFlight(ctx, repoID, doerID, branch, commitID)
	if err != nil || publication == nil {
		return nil, err
	}
	abandoned, release, err := globallock.TryLock(ctx, PublicationPushLockKey(publication.ID))
	if err != nil {
		return nil, fmt.Errorf("PublicationInFlight: %w", err)
	}
	if abandoned {
		release()
		return nil, nil //nolint:nilnil // no publication is an ordinary answer
	}
	return publication, nil
}

// checkPrivateCommits refuses a write that would copy private commits out of the area that holds them, for everyone and under any ref.
// Only publishing exactly the commit that was tested gets through. objectDirs hold objects of commitID that target may lack.
func checkPrivateCommits(ctx context.Context, doer *user_model.User, target *repo_model.Repository, branch, commitID string, objectDirs []string) error {
	source, ownAreaID := target, int64(0)
	if target.IsPrivateArea() {
		area, err := branchroom_model.GetAreaByHiddenRepoID(ctx, target.ID)
		if err != nil {
			return err
		}
		ownAreaID = area.ID
		if source, err = repo_model.GetRepositoryByID(ctx, area.RepoID); err != nil {
			return err
		}
	}
	var newCommits []string
	for ; source != nil; source = source.BaseRepo {
		if err := source.GetBaseRepo(ctx); err != nil {
			return err
		}
		areas, err := branchroom_model.FindAreasByRepoID(ctx, source.ID)
		if err != nil {
			return err
		}
		areas = slices.DeleteFunc(areas, func(area *branchroom_model.Area) bool { return area.ID == ownAreaID })
		if len(areas) == 0 {
			continue
		}
		if newCommits == nil {
			env := append(os.Environ(), private.GitAlternativeObjectDirectories+"="+strings.Join(objectDirs, string(filepath.ListSeparator)))
			output, _, err := gitcmd.NewCommand("rev-list").AddDynamicArguments(commitID).AddArguments("--not", "--all").WithEnv(env).WithRepo(target).RunStdString(ctx)
			if err != nil {
				return fmt.Errorf("checkPrivateCommits: list commits new to %d: %w", target.ID, err)
			}
			if newCommits = strings.Fields(output); len(newCommits) == 0 {
				return nil
			}
		}
		for _, area := range areas {
			hidden, err := repo_model.GetRepositoryByID(ctx, area.HiddenRepoID)
			if err != nil {
				return err
			}
			found, err := holdsPrivateCommit(ctx, hidden, newCommits)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			if doer != nil {
				publishing, err := PublicationInFlight(ctx, target.ID, doer.ID, branch, commitID)
				if err != nil {
					return err
				}
				if publishing != nil {
					continue
				}
				role, err := branchroom_model.GetAreaRole(ctx, area.ScopeID, doer.ID, timeutil.TimeStampNow())
				if err != nil {
					return err
				}
				if role != "" {
					return util.NewPermissionDeniedErrorf("These commits are in the private area %q, so nothing was changed. To make them public, open a private pull request and use Publish.", area.Name)
				}
			}
			return util.ErrorWrapTranslatable(util.NewPermissionDeniedErrorf("This contains commits that can't be published here."), "repo.private.commits_refused")
		}
	}
	return nil
}

// CheckPrivatePush is checkPrivateCommits for a push whose objects are still in quarantine.
func CheckPrivatePush(ctx context.Context, doer *user_model.User, target *repo_model.Repository, refFullName, commitID string, objectDirs []string) error {
	return checkPrivateCommits(ctx, doer, target, strings.TrimPrefix(refFullName, "refs/heads/"), commitID, objectDirs)
}

func holdsPrivateCommit(ctx context.Context, hidden *repo_model.Repository, commitIDs []string) (bool, error) {
	stdout, _, err := gitcmd.NewCommand("cat-file", "--batch-check=%(objectname)").WithRepo(hidden).WithStdinBytes([]byte(strings.Join(commitIDs, "\n") + "\n")).RunStdString(ctx)
	if err != nil {
		return false, fmt.Errorf("holdsPrivateCommit: %w", err)
	}
	revs := make([]string, 0, len(commitIDs))
	for line := range strings.Lines(stdout) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasSuffix(line, " missing") {
			revs = append(revs, line)
		}
	}
	if len(revs) == 0 {
		return false, nil
	}
	public, _, err := gitcmd.NewCommand("for-each-ref", "--format=^%(objectname)").AddDynamicArguments(AreaPublicRefPrefix, AreaOldPublicRefPrefix).WithRepo(hidden).RunStdString(ctx)
	if err != nil {
		return false, fmt.Errorf("holdsPrivateCommit: %w", err)
	}
	stdout, _, err = gitcmd.NewCommand("rev-list", "--max-count=1", "--stdin").WithRepo(hidden).WithStdinBytes([]byte(strings.Join(revs, "\n") + "\n" + public)).RunStdString(ctx)
	if err != nil {
		return false, fmt.Errorf("holdsPrivateCommit: %w", err)
	}
	return strings.TrimSpace(stdout) != "", nil
}
