// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

type IssueFieldKind string

const (
	IssueFieldText     IssueFieldKind = "text"
	IssueFieldNumber   IssueFieldKind = "number"
	IssueFieldDate     IssueFieldKind = "date"
	IssueFieldSelect   IssueFieldKind = "select"
	IssueFieldCheckbox IssueFieldKind = "checkbox"
)

var IssueFieldKinds = []IssueFieldKind{IssueFieldText, IssueFieldNumber, IssueFieldDate, IssueFieldSelect, IssueFieldCheckbox}

const maxIssueFieldsPerRepo = 50

// IssueField is a custom field a repository defines for its issues
type IssueField struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(repo_name) NOT NULL"`
	Name        string             `xorm:"VARCHAR(64) NOT NULL"`
	LowerName   string             `xorm:"VARCHAR(64) UNIQUE(repo_name) NOT NULL"`
	Kind        IssueFieldKind     `xorm:"VARCHAR(16) NOT NULL"`
	Position    int                `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`

	Options []*IssueFieldOption `xorm:"-"`
}

type IssueFieldOption struct {
	ID        int64  `xorm:"pk autoincr"`
	FieldID   int64  `xorm:"UNIQUE(field_name) NOT NULL"`
	Name      string `xorm:"VARCHAR(64) NOT NULL"`
	LowerName string `xorm:"VARCHAR(64) UNIQUE(field_name) NOT NULL"`
	Position  int    `xorm:"NOT NULL DEFAULT 0"`
}

func init() {
	db.RegisterModel(new(IssueField))
	db.RegisterModel(new(IssueFieldOption))
	db.RegisterModel(new(IssueFieldValue))
}

func (f *IssueField) OptionByID(id int64) *IssueFieldOption {
	for _, o := range f.Options {
		if o.ID == id {
			return o
		}
	}
	return nil
}

func (f *IssueField) OptionByName(name string) *IssueFieldOption {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, o := range f.Options {
		if o.LowerName == lower {
			return o
		}
	}
	return nil
}

// FindIssueField matches a field by ID or, case-insensitively, by name
func FindIssueField(fields []*IssueField, ref string) *IssueField {
	lower := strings.ToLower(strings.TrimSpace(ref))
	for _, f := range fields {
		if f.LowerName == lower {
			return f
		}
	}
	for _, f := range fields {
		if strconv.FormatInt(f.ID, 10) == lower {
			return f
		}
	}
	return nil
}

func cleanFieldName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.ContainsFunc(name, unicode.IsControl) || strings.ContainsAny(name, ",:|") {
		return "", util.NewInvalidArgumentErrorf("names must be 1 to 64 characters without commas, colons, bars or control characters")
	}
	return name, nil
}

// cleanOptionNames validates select options, keeping their order and refusing duplicates
func cleanOptionNames(names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	seen := make(map[string]bool)
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			continue
		}
		n, err := cleanFieldName(n)
		if err != nil {
			return nil, err
		}
		if seen[strings.ToLower(n)] {
			return nil, util.NewInvalidArgumentErrorf("option %q is listed twice", n)
		}
		seen[strings.ToLower(n)] = true
		out = append(out, n)
	}
	if len(out) > 100 {
		return nil, util.NewInvalidArgumentErrorf("a field can have at most 100 options")
	}
	return out, nil
}

func GetIssueFields(ctx context.Context, repoID int64) ([]*IssueField, error) {
	var fields []*IssueField
	if err := db.GetEngine(ctx).Where("repo_id = ?", repoID).OrderBy("position ASC, id ASC").Find(&fields); err != nil {
		return nil, fmt.Errorf("GetIssueFields: %w", err)
	}
	if len(fields) == 0 {
		return fields, nil
	}
	ids := make([]int64, len(fields))
	byID := make(map[int64]*IssueField, len(fields))
	for i, f := range fields {
		ids[i], byID[f.ID] = f.ID, f
	}
	var options []*IssueFieldOption
	if err := db.GetEngine(ctx).In("field_id", ids).OrderBy("position ASC, id ASC").Find(&options); err != nil {
		return nil, fmt.Errorf("GetIssueFields: %w", err)
	}
	for _, o := range options {
		byID[o.FieldID].Options = append(byID[o.FieldID].Options, o)
	}
	return fields, nil
}

func GetIssueField(ctx context.Context, repoID, id int64) (*IssueField, error) {
	fields, err := GetIssueFields(ctx, repoID)
	if err != nil {
		return nil, err
	}
	for _, f := range fields {
		if f.ID == id {
			return f, nil
		}
	}
	return nil, util.NewNotExistErrorf("issue field does not exist")
}

func CreateIssueField(ctx context.Context, repoID int64, name string, kind IssueFieldKind, options []string) (*IssueField, error) {
	name, err := cleanFieldName(name)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(IssueFieldKinds, kind) {
		return nil, util.NewInvalidArgumentErrorf("invalid field kind %q", kind)
	}
	if options, err = cleanOptionNames(options); err != nil {
		return nil, err
	}
	if kind == IssueFieldSelect && len(options) == 0 {
		return nil, util.NewInvalidArgumentErrorf("a select field needs at least one option")
	}
	if kind != IssueFieldSelect && len(options) > 0 {
		return nil, util.NewInvalidArgumentErrorf("only select fields have options")
	}
	field := &IssueField{RepoID: repoID, Name: name, LowerName: strings.ToLower(name), Kind: kind}
	return field, db.WithTx(ctx, func(ctx context.Context) error {
		count, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Count(new(IssueField))
		if err != nil {
			return err
		}
		if count >= maxIssueFieldsPerRepo {
			return util.NewInvalidArgumentErrorf("a repository can have at most %d fields", maxIssueFieldsPerRepo)
		}
		if exist, err := db.GetEngine(ctx).Where("repo_id = ? AND lower_name = ?", repoID, field.LowerName).Exist(new(IssueField)); err != nil {
			return err
		} else if exist {
			return util.NewAlreadyExistErrorf("a field named %q already exists", name)
		}
		field.Position = int(count)
		if err := db.Insert(ctx, field); err != nil {
			return err
		}
		return addFieldOptions(ctx, field, options)
	})
}

func addFieldOptions(ctx context.Context, field *IssueField, names []string) error {
	for _, n := range names {
		if field.OptionByName(n) != nil {
			continue
		}
		o := &IssueFieldOption{FieldID: field.ID, Name: n, LowerName: strings.ToLower(n), Position: len(field.Options)}
		if err := db.Insert(ctx, o); err != nil {
			return err
		}
		field.Options = append(field.Options, o)
	}
	return nil
}

// UpdateIssueField renames a field and sets its select options in order, keeping the values of options that stay
func UpdateIssueField(ctx context.Context, field *IssueField, name string, options []string) error {
	name, err := cleanFieldName(name)
	if err != nil {
		return err
	}
	if options, err = cleanOptionNames(options); err != nil {
		return err
	}
	if field.Kind == IssueFieldSelect && len(options) == 0 {
		return util.NewInvalidArgumentErrorf("a select field needs at least one option")
	}
	if field.Kind != IssueFieldSelect && len(options) > 0 {
		return util.NewInvalidArgumentErrorf("only select fields have options")
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		lower := strings.ToLower(name)
		if lower != field.LowerName {
			if exist, err := db.GetEngine(ctx).Where("repo_id = ? AND lower_name = ?", field.RepoID, lower).Exist(new(IssueField)); err != nil {
				return err
			} else if exist {
				return util.NewAlreadyExistErrorf("a field named %q already exists", name)
			}
		}
		field.Name, field.LowerName = name, lower
		if _, err := db.GetEngine(ctx).ID(field.ID).Cols("name", "lower_name").Update(field); err != nil {
			return err
		}
		if field.Kind != IssueFieldSelect {
			return nil
		}
		keep := make(map[string]int, len(options))
		for i, n := range options {
			keep[strings.ToLower(n)] = i
		}
		var removed []int64
		kept := field.Options[:0]
		for _, o := range field.Options {
			if _, ok := keep[o.LowerName]; !ok {
				removed = append(removed, o.ID)
				continue
			}
			kept = append(kept, o)
		}
		field.Options = kept
		if len(removed) > 0 {
			if _, err := db.GetEngine(ctx).In("option_id", removed).And("field_id = ?", field.ID).Delete(new(IssueFieldValue)); err != nil {
				return err
			}
			if _, err := db.GetEngine(ctx).In("id", removed).Delete(new(IssueFieldOption)); err != nil {
				return err
			}
		}
		if err := addFieldOptions(ctx, field, options); err != nil {
			return err
		}
		for _, o := range field.Options {
			if o.Position != keep[o.LowerName] {
				o.Position = keep[o.LowerName]
				if _, err := db.GetEngine(ctx).ID(o.ID).Cols("position").Update(o); err != nil {
					return err
				}
			}
		}
		slices.SortFunc(field.Options, func(a, b *IssueFieldOption) int { return a.Position - b.Position })
		return nil
	})
}

// CountIssueFieldValues tells how many issues lose a value when the field is deleted
func CountIssueFieldValues(ctx context.Context, fieldID int64) (int64, error) {
	return db.GetEngine(ctx).Where("field_id = ?", fieldID).Count(new(IssueFieldValue))
}

func DeleteIssueField(ctx context.Context, field *IssueField) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		e := db.GetEngine(ctx)
		if _, err := e.Where("field_id = ?", field.ID).Delete(new(IssueFieldValue)); err != nil {
			return err
		}
		if _, err := e.Where("field_id = ?", field.ID).Delete(new(IssueFieldOption)); err != nil {
			return err
		}
		_, err := e.ID(field.ID).Delete(new(IssueField))
		return err
	})
}

// DeleteIssueFieldsOfRepo removes the fields, their options and every value in the repository
func DeleteIssueFieldsOfRepo(ctx context.Context, repoID int64) error {
	fieldIDs := builder.Select("id").From("issue_field").Where(builder.Eq{"repo_id": repoID})
	e := db.GetEngine(ctx)
	if _, err := e.Where(builder.In("field_id", fieldIDs)).Delete(new(IssueFieldValue)); err != nil {
		return err
	}
	if _, err := e.Where(builder.In("field_id", fieldIDs)).Delete(new(IssueFieldOption)); err != nil {
		return err
	}
	_, err := e.Where("repo_id = ?", repoID).Delete(new(IssueField))
	return err
}
