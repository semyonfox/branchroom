// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"errors"
	"net/http"

	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/handover"
)

func toSuccessor(r *handover.Relation) *api.Successor {
	s := &api.Successor{Owner: r.Owner.Name, Successor: r.To.Name, IncludePrivate: r.IncludePrivate, AcceptedAt: r.AcceptedUnix.AsTimePtr(), ClaimedAt: r.ClaimedUnix.AsTimePtr()}
	if r.IsClaimed() {
		s.DecidableAt = r.ReadyUnix().AsTimePtr()
	}
	return s
}

// GetSuccessor is read-only, a token doesn't prove that a person decided
func GetSuccessor(ctx *context.APIContext) {
	// swagger:operation GET /user/successor user userGetSuccessor
	// ---
	// summary: Get who carries on with the authenticated user's repositories, and who named the user. Changes need a signed-in person in the browser
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/SuccessorOverview"

	overview := &api.SuccessorOverview{NamedBy: []*api.Successor{}}
	own, err := handover.GetRelation(ctx, ctx.Doer.ID)
	if err == nil {
		overview.Successor = toSuccessor(own)
	} else if !errors.Is(err, util.ErrNotExist) {
		ctx.APIErrorAuto(err)
		return
	}
	namedBy, err := handover.FindNamedBy(ctx, ctx.Doer)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	for _, r := range namedBy {
		overview.NamedBy = append(overview.NamedBy, toSuccessor(r))
	}
	ctx.JSON(http.StatusOK, overview)
}
