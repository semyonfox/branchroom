// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// one credential serves both logins, so their user verification is coupled
func TestWebAuthnUserVerification(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	session := loginUser(t, "user2")
	req := NewRequestWithValues(t, "POST", "/user/settings/security/webauthn/request_register", map[string]string{"name": "test-key"})
	creation := DecodeJSON(t, session.MakeRequest(t, req, http.StatusOK), &protocol.CredentialCreation{})
	assert.Equal(t, protocol.VerificationRequired, creation.Response.AuthenticatorSelection.UserVerification)
	assert.Equal(t, webauthn.CredentialParametersPQCRecommendedL3(), creation.Response.Parameters)

	session = loginUserWithPassword(t, "user32", "notpassword") // user32 has a webauthn credential
	req = NewRequest(t, "GET", "/user/webauthn/assertion")
	secondFactor := DecodeJSON(t, session.MakeRequest(t, req, http.StatusOK), &protocol.CredentialAssertion{})
	assert.Equal(t, protocol.VerificationPreferred, secondFactor.Response.UserVerification)

	session = emptyTestSession(t)
	req = NewRequest(t, "GET", "/user/webauthn/passkey/assertion") // also seeds the session for the request below
	passkey := DecodeJSON(t, session.MakeRequest(t, req, http.StatusOK), &protocol.CredentialAssertion{})
	assert.Equal(t, protocol.VerificationRequired, passkey.Response.UserVerification)

	// a malformed response used to dereference a nil user
	req = NewRequestWithJSON(t, "POST", "/user/webauthn/passkey/login", map[string]string{"bogus": "1"})
	session.MakeRequest(t, req, http.StatusForbidden)
}

func TestWebAuthnPasskeyRememberMe(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	point, err := key.PublicKey.Bytes()
	require.NoError(t, err)
	publicKey, err := webauthncbor.Marshal(webauthncose.EC2PublicKeyData{
		PublicKeyData: webauthncose.PublicKeyData{KeyType: int64(webauthncose.EllipticKey), Algorithm: int64(webauthncose.AlgES256)},
		Curve:         int64(webauthncose.P256), XCoord: point[1:33], YCoord: point[33:],
	})
	require.NoError(t, err)
	credentialID := []byte("remember-me-passkey")
	_, err = auth_model.CreateCredential(t.Context(), 2, "Passkey", &webauthn.Credential{ID: credentialID, PublicKey: publicKey})
	require.NoError(t, err)

	userHandle := make([]byte, 8)
	binary.PutVarint(userHandle, 2)

	signIn := func(t *testing.T, query string) *TestSession {
		session := emptyTestSession(t)
		assertion := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/webauthn/passkey/assertion"), http.StatusOK), &protocol.CredentialAssertion{})

		clientData, err := json.Marshal(map[string]string{
			"type": "webauthn.get", "challenge": assertion.Response.Challenge.String(), "origin": strings.TrimSuffix(setting.AppURL, "/"),
		})
		require.NoError(t, err)
		rpIDHash := sha256.Sum256([]byte(assertion.Response.RelyingPartyID))
		authData := append(rpIDHash[:], byte(protocol.FlagUserPresent|protocol.FlagUserVerified), 0, 0, 0, 0)
		clientDataHash := sha256.Sum256(clientData)
		digest := sha256.Sum256(append(slices.Clone(authData), clientDataHash[:]...))
		signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		require.NoError(t, err)

		encode := base64.RawURLEncoding.EncodeToString
		session.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/webauthn/passkey/login"+query, map[string]any{
			"id": encode(credentialID), "rawId": encode(credentialID), "type": "public-key",
			"response": map[string]string{
				"authenticatorData": encode(authData),
				"clientDataJSON":    encode(clientData),
				"signature":         encode(signature),
				"userHandle":        encode(userHandle),
			},
		}), http.StatusOK)
		session.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK)
		return session
	}

	assert.Nil(t, signIn(t, "?remember=false").GetRawCookie(setting.CookieRememberName))
	assertRememberedUntilSignOut(t, signIn(t, "?remember=true"))
}

func TestWebAuthnRename(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	session := loginUser(t, "user2")
	cred, err := auth_model.CreateCredential(t.Context(), 2, "My credential", &webauthn.Credential{ID: []byte("mine")})
	require.NoError(t, err)
	_, err = auth_model.CreateCredential(t.Context(), 2, "Other credential", &webauthn.Credential{ID: []byte("other")})
	require.NoError(t, err)

	htmlDoc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/security"), http.StatusOK).Body)
	AssertHTMLElement(t, htmlDoc, `#rename-webauthn-nickname form[action$="/webauthn/rename"]`, true)
	assert.Equal(t, "My credential", htmlDoc.Find(fmt.Sprintf(`[data-modal="#rename-webauthn-nickname"][data-modal-id="%d"]`, cred.ID)).AttrOr("data-modal-name", ""))

	rename := func(id int64, name string, expectedStatus int) *httptest.ResponseRecorder {
		req := NewRequestWithValues(t, "POST", "/user/settings/security/webauthn/rename", map[string]string{"id": strconv.FormatInt(id, 10), "name": name})
		return session.MakeRequest(t, req, expectedStatus)
	}

	rename(cred.ID, "Renamed credential", http.StatusOK)
	unittest.AssertExistsAndLoadBean(t, &auth_model.WebAuthnCredential{ID: cred.ID, Name: "Renamed credential", LowerName: "renamed credential"})

	rename(cred.ID, "RENAMED credential", http.StatusOK)
	unittest.AssertExistsAndLoadBean(t, &auth_model.WebAuthnCredential{ID: cred.ID, Name: "RENAMED credential"})

	resp := rename(cred.ID, "other CREDENTIAL", http.StatusConflict)
	assert.Equal(t, "A security key with the same nickname already exists.", test.ParseJSONError(resp.Body.Bytes()).ErrorMessage)
	unittest.AssertExistsAndLoadBean(t, &auth_model.WebAuthnCredential{ID: cred.ID, Name: "RENAMED credential"})

	rename(cred.ID, "  ", http.StatusBadRequest)
	rename(1, "Stolen credential", http.StatusNotFound)
	unittest.AssertExistsAndLoadBean(t, &auth_model.WebAuthnCredential{ID: 1, UserID: 32, Name: "WebAuthn credential"})
}
