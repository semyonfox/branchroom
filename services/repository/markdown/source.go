// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package markdown

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
)

func Source(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, commit *git.Commit, path string, offset int) (string, error) {
	var out strings.Builder
	base := repo.HTMLURL(ctx)
	pinned := "/commit/" + commit.ID.String()
	fmt.Fprintf(&out, "# %s", text(repo.FullName()))
	if path != "" {
		fmt.Fprintf(&out, "/%s", text(path))
		pinned += "/" + util.PathEscapeSegments(path)
	}
	fmt.Fprintf(&out, "\n\n[Repository index](%s/llms.txt) · [View at %s](%s/src%s)\n\n", base, commit.ID, base, pinned)
	if path == "" {
		return directory(ctx, &out, gitRepo, commit.Tree(), base, pinned, offset)
	}
	entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, path)
	if err != nil {
		return "", err
	}
	if entry.IsDir() {
		tree, err := gitRepo.GetTree(ctx, entry.ID.String())
		if err != nil {
			return "", err
		}
		return directory(ctx, &out, gitRepo, tree, base, pinned, offset)
	}
	if entry.IsSubModule() {
		fmt.Fprintf(&out, "Submodule at %s\n", entry.ID)
		return out.String(), nil
	}
	data, err := entry.Blob(gitRepo).GetBlobBytes(ctx, maxDocumentBytes)
	if err != nil {
		return "", err
	}
	raw := base + "/raw" + pinned
	fmt.Fprintf(&out, "[Raw file](%s)\n\n", raw)
	if entry.IsLink() {
		out.WriteString("Symbolic link target:\n\n")
	}
	if typesniffer.DetectContentType(data).IsRepresentableAsText() {
		writeBody(&out, string(data), maxDocumentBytes)
	} else {
		out.WriteString("Binary file. Use the raw file link to download it.\n")
	}
	return bounded(out.String(), raw), nil
}

func directory(ctx context.Context, out *strings.Builder, gitRepo *git.Repository, tree *git.Tree, base, pinned string, offset int) (string, error) {
	entries, err := tree.ListEntries(ctx, gitRepo)
	if err != nil {
		return "", err
	}
	const pageSize = 100
	for i, entry := range entries[min(offset, len(entries)):] {
		next := fmt.Sprintf("\n[More files](%s/src.md%s?offset=%d)\n", base, pinned, offset+i)
		path := pinned + "/" + url.PathEscape(entry.Name())
		name := text(entry.Name())
		if entry.IsDir() {
			name += "/"
		}
		line := fmt.Sprintf("- [%s](%s/src.md%s)", name, base, path)
		if !entry.IsDir() && !entry.IsSubModule() && !entry.IsLink() {
			line += fmt.Sprintf(" · [Raw](%s/raw%s)", base, path)
		}
		if i == pageSize || (i > 0 && out.Len()+len(line)+len(next)+1 > maxDocumentBytes) {
			out.WriteString(next)
			break
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return bounded(out.String(), base+"/src"+pinned), nil
}
