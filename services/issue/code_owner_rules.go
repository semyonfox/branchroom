// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"

	issues_model "gitea.dev/models/issues"
)

// GetPullCodeOwnerRules returns the CODEOWNERS rules for the files a pull request changes.
func GetPullCodeOwnerRules(ctx context.Context, pr *issues_model.PullRequest) ([]*issues_model.CodeOwnerRule, error) {
	rules, _, err := getMatchingCodeOwnerRules(ctx, pr)
	return rules, err
}
