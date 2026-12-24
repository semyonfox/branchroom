// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"html/template"
	"net/http"
	"strings"

	"gitea.dev/modules/git"
	"gitea.dev/modules/indexer"
	code_indexer "gitea.dev/modules/indexer/code"
	"gitea.dev/modules/indexer/code/gitgrep"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	wiki_service "gitea.dev/services/wiki"
)

const tplWikiSearch templates.TplName = "repo/wiki/search"

const maxWikiSearchSnippets = 3

type wikiSearchResult struct {
	Page      *wiki_service.EntryMeta
	Directory string
	Snippets  []template.HTML
}

// wikiSearchTerms reads qualifiers such as "path:" as plain words, a wiki has nothing to qualify
func wikiSearchTerms(keyword string) (terms []indexer.SearchTerm) {
	query, err := indexer.ParseSearchQuery(keyword)
	if err == nil && query.Path == "" && query.Language == "" && len(query.Repos) == 0 && len(query.Owners) == 0 {
		return query.Terms
	}
	for i, word := range strings.Fields(keyword) {
		if i == 16 {
			break
		}
		terms = append(terms, indexer.SearchTerm{Kind: indexer.SearchTermLiteral, Text: word})
	}
	return terms
}

func wikiSearch(ctx *context.Context, ctxWiki *wiki_service.WikiContext) {
	ctx.Data["Title"] = ctx.Tr("repo.wiki.search")
	keyword := ctx.FormTrim("q")
	ctx.Data["Keyword"] = keyword

	found, _, incomplete, err := gitgrep.PerformSearch(ctx, ctxWiki.MustGitRepo(), &gitgrep.SearchOptions{
		RepoID: ctx.Repo.Repository.ID,
		Ref:    git.RefNameFromBranch(ctx.Repo.Repository.DefaultWikiBranch),
		Terms:  wikiSearchTerms(keyword),
	})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	var results []*wikiSearchResult
	for _, file := range found {
		page, err := wiki_service.GetEntryMetaWithLastCommit(ctxWiki, file.Filename)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if !page.IsPage() {
			continue
		}
		result := &wikiSearchResult{Page: page, Directory: ctxWiki.WebDirectoryTitle(page.GitDir)}
		for _, fragment := range code_indexer.BuildResultFragments(file.Content, file.ContentMatches) {
			if len(result.Snippets) == maxWikiSearchSnippets {
				break
			}
			result.Snippets = append(result.Snippets, wikiSearchSnippet(fragment))
		}
		results = append(results, result)
	}
	ctx.Data["WikiSearchResults"] = results
	ctx.Data["WikiSearchIncomplete"] = incomplete
	ctx.HTML(http.StatusOK, tplWikiSearch)
}

func wikiSearchSnippet(fragment *code_indexer.ResultFragment) template.HTML {
	var out strings.Builder
	last := 0
	for _, match := range fragment.Matches {
		if match.Start < last {
			continue
		}
		out.WriteString(template.HTMLEscapeString(fragment.Content[last:match.Start]))
		out.WriteString("<mark>" + template.HTMLEscapeString(fragment.Content[match.Start:match.End]) + "</mark>")
		last = match.End
	}
	out.WriteString(template.HTMLEscapeString(fragment.Content[last:]))
	return template.HTML(strings.TrimSpace(out.String()))
}
