// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package convert

import (
	"context"

	issues_model "gitea.dev/models/issues"
	api "gitea.dev/modules/structs"
)

func ToAPIIssueField(f *issues_model.IssueField) *api.IssueField {
	options := make([]string, 0, len(f.Options))
	for _, o := range f.Options {
		options = append(options, o.Name)
	}
	return &api.IssueField{ID: f.ID, Name: f.Name, Kind: api.IssueFieldKind(f.Kind), Options: options}
}

// ToAPIIssueFieldValues lists the set values in field order
func ToAPIIssueFieldValues(fields []*issues_model.IssueField, values map[int64]*issues_model.IssueFieldValue) []*api.IssueFieldValue {
	out := make([]*api.IssueFieldValue, 0, len(values))
	for _, f := range fields {
		if v := f.FormatValue(values[f.ID]); v != "" {
			out = append(out, &api.IssueFieldValue{ID: f.ID, Name: f.Name, Kind: api.IssueFieldKind(f.Kind), Value: v})
		}
	}
	return out
}

// fillAPIIssueFields sets Fields on issues, loading each repository's fields once
func fillAPIIssueFields(ctx context.Context, issues []*issues_model.Issue, apiIssues []*api.Issue) error {
	ids := make([]int64, 0, len(issues))
	for _, iss := range issues {
		if !iss.IsPull {
			ids = append(ids, iss.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	values, err := issues_model.GetIssueFieldValues(ctx, ids)
	if err != nil || len(values) == 0 {
		return err
	}
	fieldsByRepo := make(map[int64][]*issues_model.IssueField)
	for i, iss := range issues {
		if values[iss.ID] == nil {
			continue
		}
		fields, ok := fieldsByRepo[iss.RepoID]
		if !ok {
			if fields, err = issues_model.GetIssueFields(ctx, iss.RepoID); err != nil {
				return err
			}
			fieldsByRepo[iss.RepoID] = fields
		}
		apiIssues[i].Fields = ToAPIIssueFieldValues(fields, values[iss.ID])
	}
	return nil
}

// FillAPIIssueFields sets the custom field values of one issue
func FillAPIIssueFields(ctx context.Context, issue *issues_model.Issue, apiIssue *api.Issue) error {
	return fillAPIIssueFields(ctx, []*issues_model.Issue{issue}, []*api.Issue{apiIssue})
}
