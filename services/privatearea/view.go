// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	auth_model "gitea.dev/models/auth"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/setting"
)

// GitView is a throwaway repository that shows one person the public refs and the private branches they may read.
// It has no objects of its own, only pointers to the stores behind it.
type GitView struct {
	Path   string
	Parent *repo_model.Repository
	Areas  []*View
	Close  func()
}

// OpenGitView returns nil unless doer may read a private branch area. Everyone else must be served
// from the public repository itself, so that their answers are the same bytes as without any area.
func OpenGitView(ctx context.Context, parent *repo_model.Repository, doer *user_model.User) (*GitView, error) {
	if !setting.Branchroom.PrivateAreas || doer == nil || !doer.IsIndividual() || !doer.IsActive || doer.ProhibitLogin || doer.MustChangePassword {
		return nil, nil //nolint:nilnil // no view is the normal answer
	}
	if scope, isToken := user_model.GetDoerTokenScope(doer); isToken {
		if allowed, err := scope.HasScope(auth_model.AccessTokenScopeReadRepository); err != nil || !allowed {
			return nil, err
		}
	}
	areas, err := FindBranchAreas(ctx, parent, doer)
	if err != nil || len(areas) == 0 {
		return nil, err
	}
	dir, cleanup, err := setting.AppDataTempDir(gitViewTempDir).MkdirTempRandom(gitViewPrefix)
	if err != nil {
		return nil, err
	}
	view := &GitView{Path: dir, Parent: parent, Areas: areas, Close: cleanup}
	if err := view.fill(ctx); err != nil {
		cleanup()
		return nil, fmt.Errorf("OpenGitView: %w", err)
	}
	return view, nil
}

const (
	gitViewTempDir = "git-repo-content"
	gitViewPrefix  = "private-view"
)

// ReopenGitView finds the view the SSH command got earlier in the same connection.
func ReopenGitView(ctx context.Context, name string, parent *repo_model.Repository, doer *user_model.User) (*GitView, error) {
	if name != filepath.Base(name) || !strings.HasPrefix(name, gitViewPrefix) {
		return nil, errors.New("ReopenGitView: invalid name")
	}
	areas, err := FindBranchAreas(ctx, parent, doer)
	if err != nil {
		return nil, err
	}
	dir := setting.AppDataTempDir(gitViewTempDir).JoinPath(name)
	if _, err := os.Stat(filepath.Join(dir, "packed-refs")); err != nil {
		return nil, err
	}
	return &GitView{Path: dir, Parent: parent, Areas: areas, Close: func() {}}, nil
}

func (view *GitView) fill(ctx context.Context) error {
	if err := git.InitRepositoryLocal(ctx, view.Path, true, view.Parent.ObjectFormatName, view.Parent.DefaultBranch); err != nil {
		return err
	}
	refs, err := listRefs(ctx, view.Parent, "refs/")
	if err != nil {
		return err
	}
	stores := []string{filepath.Join(gitrepo.RepoLocalPath(view.Parent), "objects")}
	for _, area := range view.Areas {
		stores = append(stores, filepath.Join(gitrepo.RepoLocalPath(area.Hidden), "objects"))
		private, err := listRefs(ctx, area.Hidden, privateRefPrefix)
		if err != nil {
			return err
		}
		for name, oid := range private {
			if !refNameTaken(refs, name) {
				refs[name] = oid
			}
		}
	}
	var packed strings.Builder
	names := make([]string, 0, len(refs))
	for name := range refs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		packed.WriteString(refs[name] + " " + name + "\n")
	}
	if err := os.WriteFile(filepath.Join(view.Path, "packed-refs"), []byte(packed.String()), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(view.Path, "objects", "info", "alternates"), []byte(strings.Join(stores, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	head, err := os.ReadFile(filepath.Join(gitrepo.RepoLocalPath(view.Parent), "HEAD"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(view.Path, "HEAD"), head, 0o600); err != nil {
		return err
	}
	// otherwise a push would be offered every ref of the stores behind the view, the internal ones too
	return gitcmd.NewCommand("config", "core.alternateRefsCommand", "true").WithDir(view.Path).Run(ctx)
}

const privateRefPrefix = "refs/heads/private/"

// refNameTaken also finds names Git can't hold next to each other, such as a and a/b.
func refNameTaken(refs map[string]string, name string) bool {
	if _, taken := refs[name]; taken {
		return true
	}
	for existing := range refs {
		if strings.HasPrefix(existing, name+"/") || strings.HasPrefix(name, existing+"/") {
			return true
		}
	}
	return false
}
