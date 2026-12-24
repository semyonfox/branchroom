// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"gitea.dev/modules/json"
	"gitea.dev/modules/validation"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
)

func bindStrict[T any](tmpl T) func(*context.APIContext) {
	return func(ctx *context.APIContext) {
		if !strings.Contains(ctx.Req.Header.Get("Content-Type"), "json") {
			bind(tmpl)(ctx)
			return
		}
		form := new(T)
		err := json.NewStrictDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 100*1024*1024)).Decode(form)
		if err != nil && !errors.Is(err, io.EOF) {
			ctx.APIError(http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errs := validation.Binder().Validate(ctx, form); len(errs) > 0 {
			ctx.APIError(http.StatusUnprocessableEntity, fmt.Sprintf("%s: %s", errs[0].FieldNames, errs[0].Error()))
			return
		}
		web.SetForm(ctx, form)
	}
}
