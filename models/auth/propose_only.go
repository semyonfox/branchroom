// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import "gitea.dev/modules/util"

// proposeOnlyScope is everything a propose-only token carries, the marker then narrows the writes
const proposeOnlyScope = AccessTokenScopeProposeOnly + "," + AccessTokenScopeWriteIssue + "," + AccessTokenScopeWriteRepository + "," + AccessTokenScopeReadUser

// ProposeOnly reports whether the scope is limited to opening and updating its own pull requests
func (s AccessTokenScope) ProposeOnly() (bool, error) {
	return s.HasScope(AccessTokenScopeProposeOnly)
}

// DisplayProposeOnly whether to display this as a propose-only token.
func (t *AccessToken) DisplayProposeOnly() bool {
	proposeOnly, err := t.Scope.ProposeOnly()
	return err == nil && proposeOnly
}

// PrepareProposeOnly checks what a propose-only token needs and sets its fixed scopes
func (t *AccessToken) PrepareProposeOnly() error {
	proposeOnly, err := t.Scope.ProposeOnly()
	if err != nil || !proposeOnly {
		return err
	}
	if len(t.RepositoryIDs) != 1 {
		return util.NewInvalidArgumentErrorf("a propose-only token must be limited to exactly one repository")
	}
	if t.ExpiresUnix == 0 {
		return util.NewInvalidArgumentErrorf("a propose-only token must have an end date")
	}
	if t.AgentIdentity == nil {
		return util.NewInvalidArgumentErrorf("a propose-only token must name the agent that uses it")
	}
	t.Scope = proposeOnlyScope
	return nil
}
