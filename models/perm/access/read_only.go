// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package access

import (
	perm_model "gitea.dev/models/perm"
	"gitea.dev/models/unit"
)

// readOnly caps the permission at read, so a propose-only token is treated like a stranger who can read the repository.
// The teams are dropped because some checks read a team's access mode directly.
func (p *Permission) readOnly() Permission {
	return Permission{
		AccessMode:          min(p.AccessMode, perm_model.AccessModeRead),
		units:               p.units,
		unitsMode:           capAtRead(p.unitsMode),
		everyoneAccessMode:  capAtRead(p.everyoneAccessMode),
		anonymousAccessMode: capAtRead(p.anonymousAccessMode),
	}
}

func capAtRead(modes map[unit.Type]perm_model.AccessMode) map[unit.Type]perm_model.AccessMode {
	if modes == nil {
		return nil // a nil unitsMode means AccessMode applies to every unit
	}
	capped := make(map[unit.Type]perm_model.AccessMode, len(modes))
	for unitType, mode := range modes {
		capped[unitType] = min(mode, perm_model.AccessModeRead)
	}
	return capped
}
