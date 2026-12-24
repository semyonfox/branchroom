// Copyright 2025 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package git

import (
	"context"

	asymkey_model "gitea.dev/models/asymkey"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/gituser"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	asymkey_service "gitea.dev/services/asymkey"
)

// ParseCommitsWithSignature checks if signaute of commits are corresponding to users gpg keys.
func ParseCommitsWithSignature(ctx context.Context, repo *repo_model.Repository, oldCommits []*gituser.UserCommit, repoTrustModel repo_model.TrustModelType) ([]*asymkey_model.SignCommit, error) {
	emails := make(container.Set[string])
	for _, c := range oldCommits {
		if c.GitCommit.Committer != nil {
			emails.Add(c.GitCommit.Committer.Email)
		}
	}

	emailUsers, err := user_model.GetUsersByEmails(ctx, emails.Values())
	if err != nil {
		return nil, err
	}

	return parseCommitsWithSignature(ctx, repo, oldCommits, repoTrustModel, emailUsers), nil
}

func parseCommitsWithSignature(ctx context.Context, repo *repo_model.Repository, oldCommits []*gituser.UserCommit, repoTrustModel repo_model.TrustModelType, emailUsers *user_model.EmailUserMap) []*asymkey_model.SignCommit {
	newCommits := make([]*asymkey_model.SignCommit, 0, len(oldCommits))
	memberCache := map[int64]bool{}

	for _, c := range oldCommits {
		committerUser := emailUsers.GetByEmail(c.GitCommit.Committer.Email) // FIXME: why GetUserCommitsByGitCommits uses "Author", but ParseCommitsWithSignature uses "Committer"?
		signCommit := &asymkey_model.SignCommit{
			UserCommit:   c,
			Verification: asymkey_service.ParseCommitWithSignatureCommitter(ctx, c.GitCommit, committerUser),
		}

		isOwnerMemberCollaborator := func(user *user_model.User) (bool, error) {
			return repo_model.HasAccessToRepoCodeUnit(ctx, repo, user.ID)
		}

		_ = asymkey_model.CalculateTrustStatus(signCommit.Verification, repoTrustModel, isOwnerMemberCollaborator, memberCache)

		newCommits = append(newCommits, signCommit)
	}
	return newCommits
}

// ConvertFromGitCommit converts git commits into SignCommitWithStatuses
func ConvertFromGitCommit(ctx context.Context, commits []*git.Commit, repo *repo_model.Repository, currentRef git.RefName) ([]*git_model.SignCommitWithStatuses, error) {
	emails := make(container.Set[string])
	for _, c := range commits {
		emails.Add(c.Author.Email)
		for _, p := range c.AllAuthorIdentities() {
			emails.Add(p.Email)
		}
		if c.Committer != nil {
			emails.Add(c.Committer.Email)
		}
	}
	emailUsers, err := user_model.GetUsersByEmails(ctx, emails.Values())
	if err != nil {
		return nil, err
	}

	userCommits := gituser.GetUserCommitsByGitCommitsWithEmailMap(ctx, commits, repo.Link(), currentRef, emailUsers)
	signedCommits := parseCommitsWithSignature(ctx, repo, userCommits, repo.GetTrustModel(), emailUsers)
	return ParseCommitsWithStatus(ctx, signedCommits, repo)
}

// ParseCommitsWithStatus checks commits latest statuses and calculates its worst status state
func ParseCommitsWithStatus(ctx context.Context, oldCommits []*asymkey_model.SignCommit, repo *repo_model.Repository) ([]*git_model.SignCommitWithStatuses, error) {
	if len(oldCommits) == 0 {
		return nil, nil
	}

	commitIDs := make([]string, 0, len(oldCommits))
	for _, c := range oldCommits {
		commitIDs = append(commitIDs, c.GitCommit.ID.String())
	}
	statusMap, err := git_model.GetLatestCommitStatusForRepoCommitIDs(ctx, repo.ID, commitIDs)
	if err != nil {
		return nil, err
	}

	newCommits := make([]*git_model.SignCommitWithStatuses, 0, len(oldCommits))
	for _, c := range oldCommits {
		statuses := statusMap[c.GitCommit.ID.String()]
		newCommits = append(newCommits, &git_model.SignCommitWithStatuses{
			SignCommit: c,
			Statuses:   statuses,
			Status:     git_model.CalcCommitStatus(statuses),
		})
	}
	return newCommits, nil
}
