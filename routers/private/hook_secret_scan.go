// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"net/http"
	"strings"

	"gitea.dev/modules/log"
	"gitea.dev/modules/private"
	"gitea.dev/modules/setting"
	secret_service "gitea.dev/services/secrets"
)

// assertNoPushedSecrets rejects the push when the commits it adds introduce a recognisable credential
func assertNoPushedSecrets(ctx *preReceiveContext) bool {
	if !setting.SecretScanning.PushProtection {
		return true
	}
	var tips, previous, refs []string
	emptyID := ctx.Repo.GetObjectFormat().EmptyObjectID().String()
	for i, oid := range ctx.opts.NewCommitIDs {
		oldID := ctx.opts.OldCommitIDs[i]
		if oid == emptyID || oid == oldID {
			continue
		}
		tips = append(tips, oid)
		if oldID != emptyID {
			previous = append(previous, oldID)
		}
		refs = append(refs, ctx.opts.RefFullNames[i].String())
	}

	findings, err := secret_service.ScanPush(ctx, ctx.Repo.Repository, ctx.env, tips, previous)
	if err != nil && !secret_service.IsIncompletePushScan(err) {
		log.Error("secret scan of %s: %v", ctx.Repo.Repository.FullName(), err)
		ctx.PrivateInternalErrorf("Unable to scan the pushed commits for secrets")
		return false
	}
	if len(findings) == 0 && err == nil {
		return true
	}
	target := strings.Join(refs, ", ")
	if len(refs) == 1 && strings.HasPrefix(target, "refs/heads/") {
		target = "branch " + strings.TrimPrefix(target, "refs/heads/")
	}
	if setting.SecretScanning.AllowBypass && ctx.opts.GitPushOptions.Bool(private.GitPushOptionAllowSecrets).Value() {
		if err := secret_service.RecordPushBypass(ctx, ctx.Doer.Name, ctx.Repo.Repository.FullName(), target, findings, err); err != nil {
			log.Error("record secret scan bypass for %s: %v", ctx.Repo.Repository.FullName(), err)
			ctx.PrivateInternalErrorf("Unable to record the secret push protection bypass")
			return false
		}
		return true
	}

	ctx.PrivateUserErrorf(http.StatusForbidden, "%s", secret_service.PushProtectionMessage(target, findings, err, setting.SecretScanning.AllowBypass))
	return false
}
