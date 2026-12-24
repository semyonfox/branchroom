// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/services/context"
)

const issueFieldSortPrefix = "field-"

type issueFieldFilterView struct {
	Field *issues_model.IssueField
	Raw   string
}

type queryPair struct {
	Key, Value string
}

// prepareIssueListFields reads "field.<id>" filters, "field-<id>-asc|desc" sorting and the table layout options.
// Invalid filters are dropped, so an old saved view still opens after its field changes.
func prepareIssueListFields(ctx *context.Context, repoID int64, sortType string, listOpts *issues_model.IssuesOptions) bool {
	fields, err := issues_model.GetIssueFields(ctx, repoID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return false
	}
	ctx.Data["IssueFields"] = fields
	extra := url.Values{}
	var views []issueFieldFilterView
	for _, f := range fields {
		key := "field." + strconv.FormatInt(f.ID, 10)
		raw := strings.TrimSpace(ctx.FormString(key))
		if raw == "" {
			continue
		}
		ff, err := f.ParseFilter(raw)
		if err != nil {
			continue
		}
		listOpts.FieldFilters = append(listOpts.FieldFilters, ff)
		views = append(views, issueFieldFilterView{Field: f, Raw: raw})
		extra.Set(key, raw)
	}
	if rest, ok := strings.CutPrefix(sortType, issueFieldSortPrefix); ok {
		idText, dir, _ := strings.Cut(rest, "-")
		for _, f := range fields {
			if strconv.FormatInt(f.ID, 10) == idText {
				listOpts.FieldSort = &issues_model.IssueFieldSort{Field: f, Desc: dir == "desc"}
			}
		}
	}
	if ctx.FormString("layout") == "table" {
		extra.Set("layout", "table")
		ctx.Data["IsTableLayout"] = true
		if cols := ctx.FormString("columns"); cols != "" {
			extra.Set("columns", cols)
		}
	}
	ctx.Data["ExtraListQuery"] = extra.Encode()
	ctx.Data["FieldFilterViews"] = views

	var pairs []queryPair
	for key, values := range ctx.Req.URL.Query() {
		if key == "page" || strings.HasPrefix(key, "field.") {
			continue
		}
		for _, v := range values {
			pairs = append(pairs, queryPair{Key: key, Value: v})
		}
	}
	ctx.Data["ListQueryPairs"] = pairs
	return true
}
