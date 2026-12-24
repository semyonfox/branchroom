// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"

	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

const environmentValuePrefix = "gcm1:"

func environmentCipher() (cipher.AEAD, error) {
	if !setting.HasSecretKey() {
		return nil, util.NewPermissionDeniedErrorf("environment values require a site-specific encryption key, contact your site administrator")
	}
	key, err := hkdf.Key(sha256.New, []byte(setting.SecretKey), nil, "branchroom/environment/gcm1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (v *ActionEnvironmentValue) associatedData(repoID int64) []byte {
	return fmt.Appendf(nil, "%d/%d/%d/%s", repoID, v.EnvironmentID, v.Revision, v.Name)
}

func (v *ActionEnvironmentValue) encrypt(repoID int64, value string) error {
	aead, err := environmentCipher()
	if err != nil {
		return err
	}
	sealed := aead.Seal(nil, nil, []byte(value), v.associatedData(repoID))
	v.Data = environmentValuePrefix + base64.RawStdEncoding.EncodeToString(sealed)
	return nil
}

func (v *ActionEnvironmentValue) decrypt(repoID int64) (string, error) {
	encoded, ok := strings.CutPrefix(v.Data, environmentValuePrefix)
	if !ok {
		// earlier revisions used the hex format shared with Actions secrets
		return secret.DecryptSecret(setting.SecretKey, v.Data)
	}
	aead, err := environmentCipher()
	if err != nil {
		return "", err
	}
	sealed, err := base64.RawStdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return "", err
	}
	value, err := aead.Open(nil, nil, sealed, v.associatedData(repoID))
	if err != nil {
		return "", err
	}
	return string(value), nil
}

// Decryptable tells whether SECRET_KEY still opens the value
func (v *ActionEnvironmentValue) Decryptable(repoID int64) bool {
	_, err := v.decrypt(repoID)
	return err == nil
}
