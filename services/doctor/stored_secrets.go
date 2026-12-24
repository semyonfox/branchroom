// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package doctor

import (
	"context"
	"fmt"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/modules/log"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// checkStoredSecrets only ever reports counts and row ids
func checkStoredSecrets(ctx context.Context, logger log.Logger, _ bool) error {
	checked, failed := 0, 0
	count := func(kind string, id int64, ok bool) {
		checked++
		if !ok {
			failed++
			logger.Warn("%s %d cannot be decrypted", kind, id)
		}
	}
	opens := func(value string) bool {
		_, err := secret_module.DecryptSecret(setting.SecretKey, value)
		return err == nil
	}

	if err := db.Iterate(ctx, builder.NewCond(), func(ctx context.Context, s *secret_model.Secret) error {
		count("Actions secret", s.ID, opens(s.Data))
		return nil
	}); err != nil {
		return err
	}
	if err := db.Iterate(ctx, builder.NewCond(), func(ctx context.Context, t *auth.TwoFactor) error {
		count("Two-factor secret", t.ID, t.Decryptable())
		return nil
	}); err != nil {
		return err
	}
	if err := db.Iterate(ctx, builder.Neq{"token": ""}, func(ctx context.Context, s *repo_model.GitHubSync) error {
		count("GitHub sync token", s.ID, opens(s.Token))
		return nil
	}); err != nil {
		return err
	}
	repoIDs := map[int64]int64{}
	if err := db.Iterate(ctx, builder.NewCond(), func(ctx context.Context, e *actions_model.ActionEnvironment) error {
		repoIDs[e.ID] = e.RepoID
		return nil
	}); err != nil {
		return err
	}
	if err := db.Iterate(ctx, builder.Eq{"removed": false}, func(ctx context.Context, v *actions_model.ActionEnvironmentValue) error {
		if repoID, ok := repoIDs[v.EnvironmentID]; ok {
			count("Environment value", v.ID, v.Decryptable(repoID))
		}
		return nil
	}); err != nil {
		return err
	}

	if failed > 0 {
		return fmt.Errorf("%d of %d stored secrets cannot be decrypted, SECRET_KEY is probably not the one they were saved with", failed, checked)
	}
	logger.Info("%d stored secrets can be decrypted", checked)
	return nil
}

func init() {
	Register(&Check{
		Title:     "Check that SECRET_KEY opens the stored secrets",
		Name:      "stored-secrets",
		IsDefault: false,
		Run:       checkStoredSecrets,
		Priority:  9,
	})
}
