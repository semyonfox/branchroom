// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/services/context"
)

const releaseChecksumsFileName = "SHA256SUMS"

// releaseChecksums is a file for "sha256sum -c". It is not complete when files from before hashes were recorded are left out.
func releaseChecksums(attachments []*repo_model.Attachment) (content string, complete bool) {
	complete = true
	attachments = slices.SortedFunc(slices.Values(attachments), func(a, b *repo_model.Attachment) int { return cmp.Compare(a.Name, b.Name) })
	var sb strings.Builder
	for _, a := range attachments {
		if a.HashSHA256 == "" {
			complete = false
			continue
		}
		sb.WriteString(a.HashSHA256 + "  " + a.Name + "\n")
	}
	return sb.String(), complete
}

// serveReleaseChecksums is asked after the uploaded files, so a release that brings its own SHA256SUMS keeps it
func serveReleaseChecksums(ctx *context.Context, release *repo_model.Release, fileName string) bool {
	if fileName != releaseChecksumsFileName || !ctx.Repo.Permission.CanRead(unit.TypeReleases) {
		return false
	}
	if requiredScope, ok := attachmentReadScope(unit.TypeReleases); ok {
		if context.CheckTokenScopes(ctx, requiredScope); ctx.Written() {
			return true
		}
	}
	if err := repo_model.GetReleaseAttachments(ctx, release); err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	content, _ := releaseChecksums(release.Attachments)
	if content == "" {
		return false
	}
	ctx.Resp.Header().Set("Cache-Control", "private, no-cache")
	ctx.PlainText(http.StatusOK, content)
	return true
}
