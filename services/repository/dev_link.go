// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"net/url"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

var ErrDevLinkInvalid = util.ErrorWrapTranslatable(util.ErrorWrap(util.ErrInvalidArgument, "dev environment link must be a complete https address"), "repo.settings.dev_link.invalid")

const maxDevLinkLength = 2048

// DevLink opens one branch of a repository in its dev environment
type DevLink struct {
	URL    string
	Host   string
	Branch string
}

func parseDevLinkTemplate(urlTemplate string) (*url.URL, error) {
	u, err := url.Parse(urlTemplate)
	// the host is what people judge the link by, so it can't have placeholders, a login in front or lookalike letters
	if err != nil || len(urlTemplate) > maxDevLinkLength || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsFunc(u.Host, func(r rune) bool { return r > '~' || strings.ContainsRune(`{}%\`, r) }) {
		return nil, ErrDevLinkInvalid
	}
	return u, nil
}

// SetDevLink saves the address, an empty one removes the link
func SetDevLink(ctx context.Context, repo *repo_model.Repository, urlTemplate string) error {
	urlTemplate = strings.TrimSpace(urlTemplate)
	if urlTemplate != "" {
		if _, err := parseDevLinkTemplate(urlTemplate); err != nil {
			return err
		}
	}
	return repo_model.SetDevLinkTemplate(ctx, repo.ID, urlTemplate)
}

// GetDevLink returns nil when the repository has no link
func GetDevLink(ctx context.Context, repo *repo_model.Repository, branch string) (*DevLink, error) {
	urlTemplate, err := repo_model.GetDevLinkTemplate(ctx, repo.ID)
	if err != nil || urlTemplate == "" {
		return nil, err
	}
	clone := repo.CloneLinkGeneral(ctx)
	cloneURL := clone.HTTPS
	if setting.Repository.DisableHTTPGit {
		cloneURL = clone.SSH
	}
	return fillDevLink(urlTemplate, cloneURL, branch)
}

func fillDevLink(urlTemplate, cloneURL, branch string) (*DevLink, error) {
	u, err := parseDevLinkTemplate(urlTemplate)
	if err != nil {
		return nil, err
	}
	// like the site-wide editor links, the clone address stays readable outside a query, some tools take it after a #
	path, query, hasQuery := strings.Cut(urlTemplate, "?")
	link := strings.NewReplacer("{url}", cloneURL, "{branch}", util.PathEscapeSegments(branch)).Replace(path)
	if hasQuery {
		link += "?" + strings.NewReplacer("{url}", url.QueryEscape(cloneURL), "{branch}", url.QueryEscape(branch)).Replace(query)
	}
	return &DevLink{URL: link, Host: u.Host, Branch: branch}, nil
}
