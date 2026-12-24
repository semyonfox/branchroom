// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	"errors"
	"strings"

	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/private"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	secret_service "gitea.dev/services/secrets"
)

func checkNoPushedSecrets(ctx *preReceiveContext) error {
	if !setting.SecretScanning.PushProtection {
		return nil
	}
	var tips, previous, refs []string
	emptyID := git.ObjectFormatFromName(ctx.Repo.ObjectFormatName).EmptyObjectID().String()
	for i, oid := range ctx.NewCommitIDs {
		oldID := ctx.OldCommitIDs[i]
		if oid == emptyID || oid == oldID {
			continue
		}
		tips = append(tips, oid)
		if oldID != emptyID {
			previous = append(previous, oldID)
		}
		refs = append(refs, ctx.RefFullNames[i].String())
	}

	findings, err := secret_service.ScanPush(ctx, ctx.Repo, ctx.env, tips, previous)
	if err != nil && !secret_service.IsIncompletePushScan(err) {
		log.Error("secret scan of %s: %v", ctx.Repo.FullName(), err)
		return errors.New("Unable to scan the pushed commits for secrets")
	}
	if len(findings) == 0 && err == nil {
		return nil
	}
	target := strings.Join(refs, ", ")
	if len(refs) == 1 && strings.HasPrefix(target, "refs/heads/") {
		target = "branch " + strings.TrimPrefix(target, "refs/heads/")
	}
	if setting.SecretScanning.AllowBypass && ctx.GitPushOptions.Bool(private.GitPushOptionAllowSecrets).Value() {
		if err := secret_service.RecordPushBypass(ctx, ctx.Doer.Name, ctx.Repo.FullName(), target, findings, err); err != nil {
			log.Error("record secret scan bypass for %s: %v", ctx.Repo.FullName(), err)
			return errors.New("Unable to record the secret push protection bypass")
		}
		return nil
	}

	return util.NewPermissionDeniedErrorf("%s", secret_service.PushProtectionMessage(target, findings, err, setting.SecretScanning.AllowBypass))
}
