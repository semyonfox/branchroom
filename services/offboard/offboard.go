// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package offboard ends everything a leaving person can still use
package offboard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	asymkey_model "gitea.dev/models/asymkey"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	asymkey_service "gitea.dev/services/asymkey"
	"gitea.dev/services/audit"
	auth_service "gitea.dev/services/auth"
	"gitea.dev/services/automerge"
	branchroom_service "gitea.dev/services/branchroom"
	"gitea.dev/services/mergequeue"
	org_service "gitea.dev/services/org"
	repo_service "gitea.dev/services/repository"
	user_service "gitea.dev/services/user"

	"xorm.io/builder"
)

var (
	ErrSelf      = util.NewInvalidArgumentErrorf("you can't end your own access")
	ErrLastAdmin = util.NewInvalidArgumentErrorf("the last site administrator can't be offboarded")
)

// step is one kind of access. count says how much of it is left, so the page also proves what the button did
type step struct {
	key   string
	count func(ctx context.Context, u *user_model.User) (int64, error)
	end   func(ctx context.Context, doer, u *user_model.User) error
}

// signing in is blocked first, then everything else can fail and be repeated without leaving a way in
var steps = []step{
	{"sign_in", countSignIn, endSignIn},
	{"sessions", countRows[auth_model.AuthToken]("user_id"), func(ctx context.Context, _, u *user_model.User) error {
		return auth_service.EndAllSessions(ctx, u)
	}},
	{"tokens", countRows[auth_model.AccessToken]("uid"), endTokens},
	{"keys", countRows[asymkey_model.PublicKey]("owner_id"), endKeys},
	{"github_tokens", countGitHubTokens, endGitHubTokens},
	{"passkeys", countRows[auth_model.WebAuthnCredential]("user_id"), endPasskeys},
	{"applications", countApplications, endApplications},
	{"private_areas", countPrivateAreas, func(ctx context.Context, doer, u *user_model.User) error {
		if !setting.Branchroom.Enabled && !setting.Branchroom.PrivateAreas {
			return nil
		}
		return branchroom_service.RevokeAllDirectUserGrants(ctx, u.ID, branchroom_service.ActorFromUser(doer))
	}},
	{"report_readers", countRows[branchroom_model.ReportReader]("user_id"), func(ctx context.Context, _, u *user_model.User) error {
		return db.DeleteBeans(ctx, &branchroom_model.ReportReader{UserID: u.ID})
	}},
	{"merges", countMerges, endMerges},
	{"environment_tokens", countRows[actions_model.ActionEnvironmentToken]("created_by_id"), endEnvironmentTokens},
	{"task_agents", countRows[branchroom_model.TaskAgent]("user_id"), func(ctx context.Context, _, u *user_model.User) error {
		return branchroom_model.DeleteTaskAgentsOfUser(ctx, u.ID)
	}},
	{"collaborations", countRows[repo_model.Collaboration]("user_id"), endCollaborations},
	{"organisations", countRows[organization.OrgUser]("uid"), endOrganizations},
}

// Access is how much of one kind of access an account still has
type Access struct {
	Key   string
	Count int64
}

// HasHelp tells the page which kinds need a line of explanation
func (a Access) HasHelp() bool {
	return slices.Contains([]string{"sessions", "github_tokens", "applications", "private_areas", "organisations"}, a.Key)
}

// FindAccess lists what the button would end
func FindAccess(ctx context.Context, u *user_model.User) ([]Access, error) {
	access := make([]Access, 0, len(steps))
	for _, s := range steps {
		count, err := s.count(ctx, u)
		if err != nil {
			return nil, fmt.Errorf("FindAccess %s: %w", s.key, err)
		}
		access = append(access, Access{Key: s.key, Count: count})
	}
	return access, nil
}

// EndAccess ends all access of the user and can be repeated. It returns the kinds that failed, joined with their errors
func EndAccess(ctx context.Context, doer, u *user_model.User) (failed []string, err error) {
	if doer.ID == u.ID {
		return nil, ErrSelf
	}
	if user_model.IsLastAdminUser(ctx, u) {
		return nil, ErrLastAdmin
	}
	for i, s := range steps {
		if stepErr := s.end(ctx, doer, u); stepErr != nil {
			failed = append(failed, s.key)
			err = errors.Join(err, fmt.Errorf("EndAccess %s: %w", s.key, stepErr))
			if i == 0 {
				break // new sessions and tokens could be made while the rest is taken away
			}
		}
	}
	audit.RecordAs(ctx, doer, audit_model.UserOffboard, u, "failed", util.IfZero(strings.Join(failed, ", "), "none"))
	return failed, err
}

// FindResponsibleTokens lists the agent tokens of bot accounts that name the person as responsible. Someone else has to take them over
func FindResponsibleTokens(ctx context.Context, u *user_model.User) ([]*auth_model.AccessToken, error) {
	var tokens []*auth_model.AccessToken
	err := db.GetEngine(ctx).Select("access_token.*").
		Join("INNER", "branchroom_token_identity", "branchroom_token_identity.token_id = access_token.id").
		Where("access_token.uid <> ?", u.ID).
		And(builder.Eq{"LOWER(branchroom_token_identity.sponsor)": u.LowerName}).
		Asc("access_token.id").Find(&tokens)
	return tokens, err
}

func countRows[T any](column string) func(context.Context, *user_model.User) (int64, error) {
	return func(ctx context.Context, u *user_model.User) (int64, error) {
		return db.GetEngine(ctx).Where(builder.Eq{column: u.ID}).Count(new(T))
	}
}

func countGitHubTokens(ctx context.Context, u *user_model.User) (int64, error) {
	accounts, err := countRows[repo_model.GitHubAccount]("user_id")(ctx, u)
	if err != nil {
		return 0, err
	}
	projects, err := db.GetEngine(ctx).Where(builder.Eq{"connected_by_id": u.ID}.And(builder.Neq{"token": ""})).Count(new(repo_model.GitHubSync))
	return accounts + projects, err
}

func countSignIn(_ context.Context, u *user_model.User) (int64, error) {
	return util.Iif[int64](u.ProhibitLogin, 0, 1), nil
}

func endSignIn(ctx context.Context, _, u *user_model.User) error {
	if err := user_service.UpdateAuth(ctx, u, &user_service.UpdateAuthOptions{ProhibitLogin: optional.Some(true)}); err != nil {
		return err
	}
	if !u.IsAdmin {
		return nil
	}
	return user_service.UpdateUser(ctx, u, &user_service.UpdateOptions{IsAdmin: user_service.UpdateOptionFieldFromValue(false)})
}

func endTokens(ctx context.Context, doer, u *user_model.User) error {
	tokens, err := db.Find[auth_model.AccessToken](ctx, auth_model.ListAccessTokensOptions{UserID: u.ID})
	if err != nil {
		return err
	}
	for _, token := range tokens {
		if err := auth_model.DeleteAccessTokenByID(ctx, token.ID, u.ID); err != nil {
			return err
		}
		audit.RecordAs(ctx, doer, audit_model.UserAccessTokenRemove, u, "token", token.Name)
	}
	return nil
}

func endKeys(ctx context.Context, doer, u *user_model.User) error {
	keys, err := db.Find[asymkey_model.PublicKey](ctx, asymkey_model.FindPublicKeyOptions{OwnerID: u.ID})
	if err != nil || len(keys) == 0 {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("owner_id = ?", u.ID).Delete(new(asymkey_model.PublicKey)); err != nil {
		return err
	}
	for _, key := range keys {
		if key.Type == asymkey_model.KeyTypePrincipal {
			audit.RecordAs(ctx, doer, audit_model.UserKeyPrincipalRemove, u, "key", key.Name)
		} else {
			audit.RecordAs(ctx, doer, audit_model.UserKeySSHRemove, u, "fingerprint", key.Fingerprint)
		}
	}
	return errors.Join(asymkey_service.RewriteAllPublicKeys(ctx), asymkey_service.RewriteAllPrincipalKeys(ctx))
}

func endPasskeys(ctx context.Context, doer, u *user_model.User) error {
	credentials, err := auth_model.GetWebAuthnCredentialsByUID(ctx, u.ID)
	if err != nil {
		return err
	}
	for _, credential := range credentials {
		if _, err := auth_model.DeleteCredential(ctx, u.ID, credential.ID); err != nil {
			return err
		}
		audit.RecordAs(ctx, doer, audit_model.UserWebAuthRemove, u, "credential", credential.Name)
	}
	return nil
}

func countApplications(ctx context.Context, u *user_model.User) (int64, error) {
	grants, err := db.GetEngine(ctx).Where("user_id = ?", u.ID).Count(new(auth_model.OAuth2Grant))
	if err != nil {
		return 0, err
	}
	owned, err := db.GetEngine(ctx).Where("uid = ?", u.ID).Count(new(auth_model.OAuth2Application))
	return grants + owned, err
}

func endApplications(ctx context.Context, doer, u *user_model.User) error {
	var owned []*auth_model.OAuth2Application
	if err := db.GetEngine(ctx).Where("uid = ?", u.ID).Find(&owned); err != nil {
		return err
	}
	grants, err := auth_model.GetOAuth2GrantsByUserID(ctx, u.ID)
	if err != nil {
		return err
	}
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		return auth_model.DeleteOAuth2RelictsByUserID(ctx, u.ID)
	}); err != nil {
		return err
	}
	for _, app := range owned {
		audit.RecordAs(ctx, doer, audit_model.UserOAuth2ApplicationRemove, u, "oauth2_application", app.Name)
	}
	for _, grant := range grants {
		audit.RecordAs(ctx, doer, audit_model.UserOAuth2ApplicationRevoke, u, "oauth2_application", grant.Application.Name)
	}
	return nil
}

func countPrivateAreas(ctx context.Context, u *user_model.User) (count int64, err error) {
	if !setting.Branchroom.Enabled && !setting.Branchroom.PrivateAreas {
		return 0, nil
	}
	grants, err := branchroom_model.FindUserAccess(ctx, u.ID)
	for _, grant := range grants {
		if grant.SubjectType == branchroom_model.SubjectTypeUser { // team grants end with the organisation membership
			count++
		}
	}
	return count, err
}

// endGitHubTokens drops the tokens the person pasted, which would keep sending comments and commits to GitHub
func endGitHubTokens(ctx context.Context, doer, u *user_model.User) error {
	if err := repo_model.ForgetGitHubTokensOf(ctx, u.ID); err != nil {
		return err
	}
	if count, err := countRows[repo_model.GitHubAccount]("user_id")(ctx, u); err != nil || count == 0 {
		return err
	}
	if err := repo_model.DeleteGitHubAccount(ctx, u.ID); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.UserGitHubAccountUnlink, u)
	return nil
}

func countMerges(ctx context.Context, u *user_model.User) (int64, error) {
	scheduled, err := db.GetEngine(ctx).Where("doer_id = ?", u.ID).Count(new(pull_model.AutoMerge))
	if err != nil {
		return 0, err
	}
	queued, err := db.GetEngine(ctx).Where("enqueuer_id = ?", u.ID).Count(new(pull_model.MergeQueueEntry))
	return scheduled + queued, err
}

func endMerges(ctx context.Context, doer, u *user_model.User) error {
	var scheduled, queued []int64
	if err := db.GetEngine(ctx).Table(new(pull_model.AutoMerge)).Where("doer_id = ?", u.ID).Cols("pull_id").Find(&scheduled); err != nil {
		return err
	}
	if err := db.GetEngine(ctx).Table(new(pull_model.MergeQueueEntry)).Where("enqueuer_id = ?", u.ID).Cols("pull_id").Find(&queued); err != nil {
		return err
	}
	endEach := func(pullIDs []int64, end func(context.Context, *user_model.User, *issues_model.PullRequest, access_model.Permission) error) error {
		for _, id := range pullIDs {
			pr, err := issues_model.GetPullRequestByID(ctx, id)
			if err != nil {
				return err
			}
			if err := pr.LoadBaseRepo(ctx); err != nil {
				return err
			}
			perm, err := access_model.GetDoerRepoPermission(ctx, pr.BaseRepo, doer)
			if err != nil {
				return err
			}
			if err := end(ctx, doer, pr, perm); err != nil && !errors.Is(err, util.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	return errors.Join(
		endEach(scheduled, automerge.CancelScheduledAutoMerge),
		endEach(queued, func(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, perm access_model.Permission) error {
			return mergequeue.Dequeue(ctx, doer, perm, pr)
		}),
	)
}

func endEnvironmentTokens(ctx context.Context, doer, u *user_model.User) error {
	tokens, err := actions_model.FindEnvironmentTokensByCreator(ctx, u.ID)
	if err != nil {
		return err
	}
	for _, token := range tokens {
		env, err := actions_model.GetEnvironmentByID(ctx, token.EnvironmentID)
		if err != nil {
			return err
		}
		repo, err := repo_model.GetRepositoryByID(ctx, env.RepoID)
		if err != nil {
			return err
		}
		if err := actions_service.DeleteEnvironmentToken(ctx, doer, repo, env, token.ID); err != nil {
			return err
		}
	}
	return nil
}

func endCollaborations(ctx context.Context, _, u *user_model.User) error {
	collaborations, err := db.Find[repo_model.Collaboration](ctx, &repo_model.FindCollaborationOptions{CollaboratorID: u.ID})
	if err != nil {
		return err
	}
	for _, collaboration := range collaborations {
		repo, err := repo_model.GetRepositoryByID(ctx, collaboration.RepoID)
		if err != nil {
			return err
		}
		if err := repo_service.DeleteCollaboration(ctx, repo, u); err != nil {
			return err
		}
	}
	return nil
}

func endOrganizations(ctx context.Context, _, u *user_model.User) (err error) {
	orgs, err := organization.GetUserOrganizations(ctx, u.ID)
	if err != nil {
		return err
	}
	for _, org := range orgs {
		// the last owner stays until someone else owns the organisation, the page keeps listing it
		if removeErr := org_service.RemoveOrgUser(ctx, org, u); removeErr != nil && !organization.IsErrLastOrgOwner(removeErr) {
			err = errors.Join(err, removeErr)
		}
	}
	return err
}
