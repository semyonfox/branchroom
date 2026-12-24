// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// IssueFieldValue holds one issue's value for one field in the column matching the field's kind.
// An unset value, or an unticked checkbox, has no row.
type IssueFieldValue struct {
	ID          int64              `xorm:"pk autoincr"`
	IssueID     int64              `xorm:"UNIQUE(issue_field) NOT NULL"`
	FieldID     int64              `xorm:"UNIQUE(issue_field) INDEX NOT NULL"`
	TextValue   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	NumberValue float64            `xorm:"NOT NULL DEFAULT 0"`
	DateValue   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	OptionID    int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	BoolValue   bool               `xorm:"NOT NULL DEFAULT false"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

// ParseValue reads the text form used by forms, REST and MCP. An empty string clears the value.
func (f *IssueField) ParseValue(raw string) (*IssueFieldValue, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil //nolint:nilnil // nil means unset
	}
	v := &IssueFieldValue{FieldID: f.ID}
	switch f.Kind {
	case IssueFieldText:
		if utf8.RuneCountInString(raw) > 255 || strings.ContainsFunc(raw, unicode.IsControl) {
			return nil, util.NewInvalidArgumentErrorf("%s must be one line of at most 255 characters", f.Name)
		}
		v.TextValue = raw
	case IssueFieldNumber:
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, util.NewInvalidArgumentErrorf("%s must be a number", f.Name)
		}
		v.NumberValue = n
	case IssueFieldDate:
		d, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			return nil, util.NewInvalidArgumentErrorf("%s must be a date like 2026-01-31", f.Name)
		}
		v.DateValue = timeutil.TimeStamp(d.Unix())
	case IssueFieldSelect:
		o := f.OptionByName(raw)
		if o == nil {
			return nil, util.NewInvalidArgumentErrorf("%s has no option %q", f.Name, raw)
		}
		v.OptionID = o.ID
	case IssueFieldCheckbox:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, util.NewInvalidArgumentErrorf("%s must be true or false", f.Name)
		}
		if !b {
			return nil, nil //nolint:nilnil // an unticked checkbox is stored as unset
		}
		v.BoolValue = true
	default:
		return nil, util.NewInvalidArgumentErrorf("unknown field kind %q", f.Kind)
	}
	return v, nil
}

// FormatValue gives the text form that ParseValue reads back, or "" when unset
func (f *IssueField) FormatValue(v *IssueFieldValue) string {
	if v == nil {
		return ""
	}
	switch f.Kind {
	case IssueFieldText:
		return v.TextValue
	case IssueFieldNumber:
		return strconv.FormatFloat(v.NumberValue, 'f', -1, 64)
	case IssueFieldDate:
		return v.DateValue.AsTimeInLocation(time.UTC).Format(time.DateOnly)
	case IssueFieldSelect:
		if o := f.OptionByID(v.OptionID); o != nil {
			return o.Name
		}
	case IssueFieldCheckbox:
		if v.BoolValue {
			return "true"
		}
	}
	return ""
}

// GetIssueFieldValues returns values keyed by issue ID, then field ID
func GetIssueFieldValues(ctx context.Context, issueIDs []int64) (map[int64]map[int64]*IssueFieldValue, error) {
	res := make(map[int64]map[int64]*IssueFieldValue)
	err := db.QueryAndProcessByChunk(issueIDs, func(chunk []int64) (out []*IssueFieldValue, err error) {
		err = db.GetEngine(ctx).In("issue_id", chunk).Find(&out)
		return out, err
	}, func(v *IssueFieldValue) error {
		if res[v.IssueID] == nil {
			res[v.IssueID] = make(map[int64]*IssueFieldValue)
		}
		res[v.IssueID][v.FieldID] = v
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("GetIssueFieldValues: %w", err)
	}
	return res, nil
}

// SetIssueFieldValue stores value, or removes the stored value when it is nil
func SetIssueFieldValue(ctx context.Context, issueID int64, field *IssueField, value *IssueFieldValue) error {
	e := db.GetEngine(ctx)
	if value == nil {
		_, err := e.Where("issue_id = ? AND field_id = ?", issueID, field.ID).Delete(new(IssueFieldValue))
		return err
	}
	value.IssueID, value.FieldID = issueID, field.ID
	affected, err := e.Where("issue_id = ? AND field_id = ?", issueID, field.ID).
		Cols("text_value", "number_value", "date_value", "option_id", "bool_value", "updated_unix").Update(value)
	if err != nil || affected > 0 {
		return err
	}
	return db.Insert(ctx, value)
}

func (f *IssueField) valueColumn() string {
	switch f.Kind {
	case IssueFieldText:
		return "text_value"
	case IssueFieldNumber:
		return "number_value"
	case IssueFieldDate:
		return "date_value"
	case IssueFieldSelect:
		return "option_id"
	default:
		return "bool_value"
	}
}

// IssueFieldFilter matches issues whose value is in Equal or between Min and Max. Unset matches issues without a value.
type IssueFieldFilter struct {
	Field    *IssueField
	Unset    bool
	Equal    []any
	Min, Max any
}

func (ff *IssueFieldFilter) cond() builder.Cond {
	valueCond := builder.NewCond().And(builder.Eq{"field_id": ff.Field.ID})
	col := ff.Field.valueColumn()
	if len(ff.Equal) > 0 {
		valueCond = valueCond.And(builder.In(col, ff.Equal...))
	}
	if ff.Min != nil {
		valueCond = valueCond.And(builder.Gte{col: ff.Min})
	}
	if ff.Max != nil {
		valueCond = valueCond.And(builder.Lte{col: ff.Max})
	}
	sub := builder.Select("issue_id").From("issue_field_value").Where(valueCond)
	if ff.Unset {
		return builder.NotIn("issue.id", sub)
	}
	return builder.In("issue.id", sub)
}

// ParseFilter reads "none", a "|" separated list of values, or a "min..max" range for numbers and dates
func (f *IssueField) ParseFilter(raw string) (*IssueFieldFilter, error) {
	raw = strings.TrimSpace(raw)
	ff := &IssueFieldFilter{Field: f}
	if raw == "none" || (f.Kind == IssueFieldCheckbox && raw == "false") {
		ff.Unset = true
		return ff, nil
	}
	if lo, hi, ok := strings.Cut(raw, ".."); ok && (f.Kind == IssueFieldNumber || f.Kind == IssueFieldDate) {
		for _, bound := range []struct {
			raw    string
			target *any
		}{{lo, &ff.Min}, {hi, &ff.Max}} {
			if strings.TrimSpace(bound.raw) == "" {
				continue
			}
			v, err := f.ParseValue(bound.raw)
			if err != nil {
				return nil, err
			}
			*bound.target = f.columnValue(v)
		}
		return ff, nil
	}
	for part := range strings.SplitSeq(raw, "|") {
		v, err := f.ParseValue(part)
		if err != nil {
			return nil, err
		}
		if v != nil {
			ff.Equal = append(ff.Equal, f.columnValue(v))
		}
	}
	if len(ff.Equal) == 0 {
		return nil, util.NewInvalidArgumentErrorf("empty filter for %s", f.Name)
	}
	return ff, nil
}

func (f *IssueField) columnValue(v *IssueFieldValue) any {
	switch f.Kind {
	case IssueFieldText:
		return v.TextValue
	case IssueFieldNumber:
		return v.NumberValue
	case IssueFieldDate:
		return int64(v.DateValue)
	case IssueFieldSelect:
		return v.OptionID
	default:
		return v.BoolValue
	}
}

// IssueFieldSort orders issues by a field with unset values last in both directions
type IssueFieldSort struct {
	Field *IssueField
	Desc  bool
}

func (fs *IssueFieldSort) apply(sess db.Session) {
	var expr string
	if fs.Field.Kind == IssueFieldSelect {
		expr = "(SELECT issue_field_option.position FROM issue_field_value INNER JOIN issue_field_option ON issue_field_option.id = issue_field_value.option_id" +
			" WHERE issue_field_value.issue_id = issue.id AND issue_field_value.field_id = ?)"
	} else {
		expr = "(SELECT issue_field_value." + fs.Field.valueColumn() + " FROM issue_field_value WHERE issue_field_value.issue_id = issue.id AND issue_field_value.field_id = ?)"
	}
	dir := "ASC"
	if fs.Desc {
		dir = "DESC"
	}
	sess.OrderBy("CASE WHEN "+expr+" IS NULL THEN 1 ELSE 0 END ASC, "+expr+" "+dir, fs.Field.ID, fs.Field.ID).Desc("issue.id")
}
