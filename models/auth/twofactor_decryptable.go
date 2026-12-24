// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"encoding/base64"

	"gitea.dev/modules/secret"
)

// Decryptable tells whether SECRET_KEY still opens the stored secret
func (t *TwoFactor) Decryptable() bool {
	stored, err := base64.StdEncoding.DecodeString(t.Secret)
	if err != nil {
		return false
	}
	_, err = secret.AesDecrypt(t.getEncryptionKey(), stored)
	return err == nil
}
