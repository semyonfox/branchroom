// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	audit_model "gitea.dev/models/audit"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	secret_service "gitea.dev/services/secrets"

	"go.yaml.in/yaml/v4"
)

// ValidateEnvironmentChange checks the names before anything is written, so a bad name fails the whole change
func ValidateEnvironmentChange(set map[string]string, remove []string) error {
	for name := range set {
		if err := secret_service.ValidateName(name); err != nil {
			return util.NewInvalidArgumentErrorf("%s: %v", name, err)
		}
	}
	for _, name := range remove {
		if err := secret_service.ValidateName(name); err != nil {
			return util.NewInvalidArgumentErrorf("%s: %v", name, err)
		}
	}
	return nil
}

// doerTokenID returns the access token a request authenticated with, 0 for a session or another credential
func doerTokenID(doer *user_model.User) int64 {
	id, found := strings.CutPrefix(user_model.GetDoerCredential(doer), user_model.CredentialAccessToken+":")
	if !found {
		return 0
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	return n
}

// IsAgentRequest reports whether the doer authenticated with a token that belongs to an agent
func IsAgentRequest(ctx context.Context, doer *user_model.User) (bool, error) {
	if doer != nil && doer.IsTypeBot() {
		return true, nil
	}
	tokenID := doerTokenID(doer)
	if tokenID == 0 {
		return false, nil
	}
	identity, err := branchroom_model.GetTokenIdentity(ctx, tokenID)
	return identity != nil, err
}

// CanPullEnvironment decides whether a person may read values outside CI. Agents never can, they use
// environments through CI, whose logs the runner masks
func CanPullEnvironment(ctx context.Context, env *actions_model.ActionEnvironment, repo *repo_model.Repository, doer *user_model.User) (bool, error) {
	if doer == nil || env.PullAccess == perm.AccessModeNone {
		return false, nil
	}
	permission, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, err
	}
	if permission.UnitAccessMode(unit.TypeActions) < env.PullAccess {
		return false, nil
	}
	agent, err := IsAgentRequest(ctx, doer)
	if err != nil {
		return false, err
	}
	return !agent, nil
}

// PullEnvironmentValues returns the values and records who read them
func PullEnvironmentValues(ctx context.Context, env *actions_model.ActionEnvironment, doer *user_model.User, revision int64) (map[string]string, error) {
	values, err := actions_model.EnvironmentValues(ctx, env, revision)
	if err != nil {
		return nil, err
	}
	if revision == 0 {
		revision = env.Revision
	}
	return values, actions_model.RecordEnvironmentAccess(ctx, &actions_model.ActionEnvironmentAccess{
		EnvironmentID: env.ID, Revision: revision, Kind: actions_model.EnvironmentAccessPull, DoerID: doer.ID, TokenID: doerTokenID(doer),
	})
}

// PullEnvironmentValuesWithToken is for servers and other CI that hold an environment token instead of an account
func PullEnvironmentValuesWithToken(ctx context.Context, token string) (*actions_model.ActionEnvironment, map[string]string, error) {
	t, env, err := actions_model.GetEnvironmentByToken(ctx, token)
	if err != nil {
		return nil, nil, err
	}
	values, err := actions_model.EnvironmentValues(ctx, env, 0)
	if err != nil {
		return nil, nil, err
	}
	return env, values, actions_model.RecordEnvironmentAccess(ctx, &actions_model.ActionEnvironmentAccess{
		EnvironmentID: env.ID, Revision: env.Revision, Kind: actions_model.EnvironmentAccessToken, TokenID: t.ID,
	})
}

// CanDecideDeployment lets people with write access approve, never an agent, so a person stays responsible for every deploy
func CanDecideDeployment(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) (bool, error) {
	if doer == nil {
		return false, nil
	}
	permission, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil || !permission.CanWrite(unit.TypeActions) {
		return false, err
	}
	agent, err := IsAgentRequest(ctx, doer)
	return !agent, err
}

// DecideDeployment approves or rejects every job of the run's latest attempt that waits on the environment
func DecideDeployment(ctx context.Context, run *actions_model.ActionRun, envName string, doer *user_model.User, approve bool, comment string) error {
	pending, err := actions_model.FindPendingDeployments(ctx, run)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(pending, func(p *actions_model.PendingDeployment) bool { return strings.EqualFold(p.Environment.Name, envName) })
	if i < 0 {
		return util.NewNotExistErrorf("run %d has no deployment waiting on %q", run.ID, envName)
	}
	state := actions_model.EnvironmentRejected
	if approve {
		state = actions_model.EnvironmentApproved
	}
	if err := actions_model.DecideEnvironmentApproval(ctx, &actions_model.ActionEnvironmentApproval{
		RunID:         run.ID,
		RunAttemptID:  pending[i].Jobs[0].RunAttemptID,
		EnvironmentID: pending[i].Environment.ID,
		State:         state,
		DecidedByID:   doer.ID,
		Comment:       comment,
	}); err != nil {
		return err
	}
	if err := run.LoadRepo(ctx); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, util.Iif(approve, audit_model.EnvironmentApprove, audit_model.EnvironmentReject), run.Repo, "run", run.Index, "environment", pending[i].Environment.Name)
	return EmitJobsIfReadyByRun(run.ID)
}

// FormatEnvironmentValues writes values for a .env file or for a shell to source, in name order
func FormatEnvironmentValues(format string, values map[string]string) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(values)) {
		value := values[name]
		if format == "shell" {
			fmt.Fprintf(&b, "export %s='%s'\n", name, strings.ReplaceAll(value, "'", `'\''`))
			continue
		}
		// single quotes are literal in every dotenv parser, double quotes are only needed for what they can't hold
		if !strings.ContainsAny(value, "'\n\r") {
			fmt.Fprintf(&b, "%s='%s'\n", name, value)
			continue
		}
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`).Replace(value)
		fmt.Fprintf(&b, "%s=\"%s\"\n", name, escaped)
	}
	return b.String()
}

const environmentAccessRetentionDays = 90

// EnvironmentManifestPath lists the value names each environment needs, so a fresh clone shows what to set without holding any value
const EnvironmentManifestPath = ".branchroom/env.yaml"

func MissingFromManifest(manifest []byte, env string, names []string) ([]string, error) {
	var wanted map[string][]string
	if err := yaml.Unmarshal(manifest, &wanted); err != nil {
		return nil, fmt.Errorf("read %s: %w", EnvironmentManifestPath, err)
	}
	var missing []string
	for _, name := range wanted[env] {
		if !slices.Contains(names, name) {
			missing = append(missing, name)
		}
	}
	return missing, nil
}

// MissingFromRepoManifest reads the manifest on the default branch, nothing is missing when there is none
func MissingFromRepoManifest(ctx context.Context, repo *repo_model.Repository, env string, names []string) ([]string, error) {
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		if git.IsErrNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	blob, err := commit.GetBlobByPath(ctx, gitRepo, EnvironmentManifestPath)
	if err != nil {
		if git.IsErrNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	content, err := blob.GetBlobContent(ctx, 64*1024)
	if err != nil {
		return nil, err
	}
	return MissingFromManifest([]byte(content), env, names)
}
