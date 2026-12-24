// Copyright 2019 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	asymkey_model "gitea.dev/models/asymkey"
	"gitea.dev/models/perm"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
)

// KeyAndOwner is the response from ServNoCommand
type KeyAndOwner struct {
	Key   *asymkey_model.PublicKey `json:"key"`
	Owner *user_model.User         `json:"user"`
}

// ServNoCommand returns information about the provided key
func ServNoCommand(ctx context.Context, keyID int64) (*asymkey_model.PublicKey, *user_model.User, error) {
	reqURL := setting.LocalURL + fmt.Sprintf("api/internal/serv/none/%d", keyID)
	req := newInternalRequestAPI(ctx, reqURL, "GET")
	keyAndOwner, extra := requestJSONResp(req, &KeyAndOwner{})
	if extra.HasError() {
		return nil, nil, extra.Error
	}
	return keyAndOwner.Key, keyAndOwner.Owner, nil
}

// ServCommandResults are the results of a call to the private route serv
type ServCommandResults struct {
	IsWiki bool

	OwnerName string
	RepoName  string
	RepoID    int64

	PublicKeyID int64

	UserName        string
	UserEmail       string
	UserID          int64
	UserExtDoerData string

	RepoStoragePath string
	PrivateViewPath string // set when the user can see private branches of this repository
}

// ServPrivatePushOptions is a push the SSH command already stored in the user's private view
type ServPrivatePushOptions struct {
	RepoID   int64
	UserID   int64
	ViewName string
	Request  []byte
	Remote   string
}

// ServPrivatePush hands the push on and returns what receive-pack answered
func ServPrivatePush(ctx context.Context, opts ServPrivatePushOptions) ([]byte, ResponseExtra) {
	opts.Remote, _, _ = strings.Cut(os.Getenv("SSH_CONNECTION"), " ")
	req := newInternalRequestAPI(ctx, setting.LocalURL+"api/internal/serv/private-push", "POST", opts)
	req.SetReadWriteTimeout(0) // the hooks of a large push take their time
	answer, extra := requestJSONResp(req, &ServPrivatePushAnswer{})
	if extra.HasError() {
		return nil, extra
	}
	return answer.Output, extra
}

type ServPrivatePushAnswer struct {
	Output []byte
}

// ServCommand preps for a serv call
func ServCommand(ctx context.Context, keyID int64, ownerName, repoName string, mode perm.AccessMode, verb, lfsVerb string) (*ServCommandResults, ResponseExtra) {
	reqURL := setting.LocalURL + fmt.Sprintf("api/internal/serv/command/%d/%s/%s?mode=%d",
		keyID,
		url.PathEscape(ownerName),
		url.PathEscape(repoName),
		mode,
	)
	reqURL += "&verb=" + url.QueryEscape(verb)
	// SSH_CONNECTION starts with the client address, set by OpenSSH and by the built-in server
	if client, _, ok := strings.Cut(os.Getenv("SSH_CONNECTION"), " "); ok {
		reqURL += "&remote=" + url.QueryEscape(client)
	}
	// reqURL += "&lfs_verb=" + url.QueryEscape(lfsVerb) // TODO: actually there is no use of this parameter. In the future, the URL construction should be more flexible
	_ = lfsVerb
	req := newInternalRequestAPI(ctx, reqURL, "GET")
	return requestJSONResp(req, &ServCommandResults{})
}
