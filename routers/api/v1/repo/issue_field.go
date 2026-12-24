// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	issues_model "gitea.dev/models/issues"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	issue_service "gitea.dev/services/issue"
)

// ListIssueFields lists a repository's custom issue fields
func ListIssueFields(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/issue_fields issue issueListFields
	// ---
	// summary: List a repository's custom issue fields
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/IssueFieldList"
	//   default:
	//     "$ref": "#/responses/error"
	fields, err := issues_model.GetIssueFields(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.IssueField, 0, len(fields))
	for _, f := range fields {
		out = append(out, convert.ToAPIIssueField(f))
	}
	ctx.JSON(http.StatusOK, out)
}

// CreateIssueField adds a custom issue field
func CreateIssueField(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issue_fields issue issueCreateField
	// ---
	// summary: Add a custom issue field
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/CreateIssueFieldOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/IssueField"
	//   default:
	//     "$ref": "#/responses/error"
	form := web.GetForm[*api.CreateIssueFieldOption](ctx)
	field, err := issues_model.CreateIssueField(ctx, ctx.Repo.Repository.ID, form.Name, issues_model.IssueFieldKind(form.Kind), form.Options)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusCreated, convert.ToAPIIssueField(field))
}

func getIssueFieldForAPI(ctx *context.APIContext) *issues_model.IssueField {
	field, err := issues_model.GetIssueField(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return nil
	}
	return field
}

// EditIssueField renames a field or replaces its options
func EditIssueField(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/issue_fields/{id} issue issueEditField
	// ---
	// summary: Rename a custom issue field or replace its options. Values of removed options are cleared.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: id
	//   description: id of the field
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/EditIssueFieldOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/IssueField"
	//   default:
	//     "$ref": "#/responses/error"
	form := web.GetForm[*api.EditIssueFieldOption](ctx)
	field := getIssueFieldForAPI(ctx)
	if field == nil {
		return
	}
	name := field.Name
	if form.Name != nil {
		name = *form.Name
	}
	options := form.Options
	if options == nil {
		for _, o := range field.Options {
			options = append(options, o.Name)
		}
	}
	if err := issues_model.UpdateIssueField(ctx, field, name, options); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusOK, convert.ToAPIIssueField(field))
}

// DeleteIssueField removes a field and every value of it
func DeleteIssueField(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/issue_fields/{id} issue issueDeleteField
	// ---
	// summary: Delete a custom issue field and all its values
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: id
	//   description: id of the field
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"
	field := getIssueFieldForAPI(ctx)
	if field == nil {
		return
	}
	if err := issues_model.DeleteIssueField(ctx, field); err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

func listIssueFieldValues(ctx *context.APIContext, issue *issues_model.Issue, fields []*issues_model.IssueField) {
	values, err := issues_model.GetIssueFieldValues(ctx, []int64{issue.ID})
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, convert.ToAPIIssueFieldValues(fields, values[issue.ID]))
}

// ListIssueFieldValues lists the custom field values set on an issue
func ListIssueFieldValues(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/issues/{index}/fields issue issueListFieldValues
	// ---
	// summary: List an issue's custom field values
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the issue
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/IssueFieldValueList"
	//   default:
	//     "$ref": "#/responses/error"
	issue := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if issue == nil {
		return
	}
	fields, err := issues_model.GetIssueFields(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	listIssueFieldValues(ctx, issue, fields)
}

// SetIssueFieldValues sets or clears custom field values of an issue
func SetIssueFieldValues(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/issues/{index}/fields issue issueSetFieldValues
	// ---
	// summary: Set or clear an issue's custom field values. All changes apply, or none.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the issue
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/SetIssueFieldsOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/IssueFieldValueList"
	//   default:
	//     "$ref": "#/responses/error"
	form := web.GetForm[*api.SetIssueFieldsOption](ctx)
	if len(form.Fields) == 0 {
		ctx.APIError(http.StatusUnprocessableEntity, "provide at least one field to update")
		return
	}
	issue := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if issue == nil {
		return
	}
	fields, err := issues_model.GetIssueFields(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	inputs := make([]issue_service.FieldInput, 0, len(form.Fields))
	for _, in := range form.Fields {
		field := issues_model.FindIssueField(fields, in.Field)
		if field == nil {
			ctx.APIError(http.StatusUnprocessableEntity, "unknown field "+in.Field)
			return
		}
		inputs = append(inputs, issue_service.FieldInput{Field: field, Value: in.Value, Expected: in.Expected})
	}
	if err := issue_service.SetIssueFields(ctx, issue, ctx.Doer, inputs); err != nil {
		if errors.Is(err, issue_service.ErrEditConflict) {
			ctx.APIError(http.StatusConflict, err.Error())
			return
		}
		ctx.APIErrorAuto(err)
		return
	}
	listIssueFieldValues(ctx, issue, fields)
}
