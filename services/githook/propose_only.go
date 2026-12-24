// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/private"
	"gitea.dev/modules/util"
)

// checkProposeOnly lets a propose-only token push nothing but proposals. A branch would also run its workflows with the repository's secrets
func checkProposeOnly(opts *ReceiveOptions) error {
	if !user_model.IsProposeOnlyDoer(opts.Doer) {
		return nil
	}
	for _, ref := range opts.RefFullNames {
		if !ref.IsFor() {
			return util.NewPermissionDeniedErrorf("This token can only propose changes. Push to refs/for/<branch>/<topic> to open a pull request instead of %s.", ref)
		}
	}
	if opts.GitPushOptions.Bool(private.GitPushOptionAllowSecrets).Value() {
		return util.NewPermissionDeniedErrorf("This token can only propose changes, so it can't push past secret protection.")
	}
	return nil
}
