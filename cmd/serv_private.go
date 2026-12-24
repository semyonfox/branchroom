// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/private"
	"gitea.dev/modules/process"
	"gitea.dev/services/privatearea"
)

// runPrivatePush answers a push from someone who sees private branches. The pack is stored in their view first,
// because only the ref names that arrive with it tell whether it is for the public or a hidden repository.
func runPrivatePush(ctx context.Context, results *private.ServCommandResults) error {
	runGit := func(args ...string) error {
		var stderr bytes.Buffer
		command := process.CommandContext(ctx, gitcmd.GitExecutable, args...)
		command.Dir = results.PrivateViewPath
		command.Env = append(os.Environ(), gitcmd.CommonCmdServEnvs()...)
		command.Stdin = os.Stdin // handed over as a file, Git stops reading at the end of the pack while the client waits for the answer
		command.Stderr = &stderr
		if args[0] == "receive-pack" {
			command.Stdout = os.Stdout
		}
		if err := command.Run(); err != nil {
			return fail(ctx, "Failed to execute git command", "Failed to execute git %s: %v %s", args[0], err, stderr.String())
		}
		return nil
	}
	if err := runGit("receive-pack", "--http-backend-info-refs", "."); err != nil {
		return err
	}
	req, err := privatearea.ReadPushRequest(os.Stdin)
	if err != nil {
		return fail(ctx, "Invalid push request", "ReadPushRequest: %v", err)
	}
	if req.IsEmpty() {
		return nil
	}
	if req.HasPack() {
		if err := runGit("index-pack", "--stdin", "--fix-thin"); err != nil {
			return err
		}
	}
	output, extra := private.ServPrivatePush(ctx, private.ServPrivatePushOptions{
		RepoID: results.RepoID, UserID: results.UserID, ViewName: filepath.Base(results.PrivateViewPath), Request: req.Raw,
	})
	if extra.HasError() {
		return fail(ctx, extra.UserMsg, "ServPrivatePush failed: %s", extra.Error)
	}
	if _, err := os.Stdout.Write(output); err != nil {
		return err
	}
	if err := private.UpdatePublicKeyLastUsed(ctx, results.PublicKeyID, results.RepoID); err != nil {
		return fail(ctx, "Failed to update public key", "UpdatePublicKeyLastUsed: %v", err)
	}
	return nil
}
