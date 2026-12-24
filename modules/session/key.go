// Copyright 2025 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package session

const (
	KeyUID = "uid"

	KeyImpersonatorData = "impersonatorData"

	KeyUserHasTwoFactorAuth = "userHasTwoFactorAuth"

	KeyDashboardTab = "dashboardTab"

	KeyOAuth2PendingSignIn = "oauth2PendingSignIn"

	// KeyAccountStamp ties the session to the account's state at sign-in, so sessions can be ended without listing them
	KeyAccountStamp = "accountStamp"

	// KeySignInMethod records how the current session was authenticated so logout
	// can decide whether RP-initiated OIDC logout is appropriate.
	KeySignInMethod = "signInMethod"

	SignInMethodOAuth2 = "oauth2"
)
