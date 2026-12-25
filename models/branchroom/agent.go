// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"gitea.dev/models/db"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

type TokenIdentity struct {
	TokenID int64  `xorm:"pk"`
	Agent   string `xorm:"VARCHAR(255) NOT NULL"`
	TaskURL string `xorm:"TEXT"`
	Sponsor string `xorm:"VARCHAR(255)"`
	// 0 on tokens from before a responsible person was required, SponsorGone once the account is deleted
	SponsorID int64  `xorm:"INDEX NOT NULL DEFAULT 0"`
	Model     string `xorm:"VARCHAR(255)"`
	Harness   string `xorm:"VARCHAR(255)"`
	// the owner lets this agent approve and request changes as them
	ApprovesAsOwner bool `xorm:"NOT NULL DEFAULT false"`
}

// SponsorGone keeps a reused account ID from inheriting responsibility
const SponsorGone = -1

func (TokenIdentity) TableName() string { return "branchroom_token_identity" }

func ValidateAgentIdentity(identity *api.AgentIdentity) error {
	if identity == nil {
		return nil
	}
	if strings.TrimSpace(identity.Agent) == "" || len(identity.Agent) > 255 || len(identity.Model) > 255 || len(identity.Harness) > 255 || len(identity.Sponsor) > 255 || len(identity.TaskURL) > 2048 {
		return util.NewInvalidArgumentErrorf("agent name is required and identity fields must fit their limits")
	}
	for _, value := range []string{identity.Agent, identity.Model, identity.Harness, identity.Sponsor, identity.TaskURL} {
		if strings.ContainsFunc(value, unicode.IsControl) {
			return util.NewInvalidArgumentErrorf("agent identity cannot contain control characters")
		}
	}
	if identity.TaskURL != "" {
		u, err := url.Parse(identity.TaskURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return util.NewInvalidArgumentErrorf("task URL must be an HTTP or HTTPS URL without credentials")
		}
	}
	return nil
}

// persisted user types, without importing user and creating an auth cycle
const (
	individualUserType = 0
	botUserType        = 4
)

type identityAccount struct {
	ID            int64
	Name          string
	IsActive      bool
	ProhibitLogin bool
	Type          int
}

func (a *identityAccount) canAnswer() bool {
	return a.IsActive && !a.ProhibitLogin && a.Type == individualUserType
}

var errInvalidSponsor = util.NewInvalidArgumentErrorf("responsible person must be an existing active user")

func getSponsor(ctx context.Context, name string) (sponsor identityAccount, err error) {
	has, err := db.GetEngine(ctx).Table("user").Where("lower_name = ?", strings.ToLower(name)).Get(&sponsor)
	if err != nil {
		return sponsor, fmt.Errorf("getSponsor: %w", err)
	}
	if !has || !sponsor.canAnswer() {
		return sponsor, errInvalidSponsor
	}
	return sponsor, nil
}

func PrepareTokenIdentity(ctx context.Context, ownerID int64, identity *api.AgentIdentity) error {
	if err := ValidateAgentIdentity(identity); err != nil {
		return err
	}
	var owner identityAccount
	has, err := db.GetEngine(ctx).Table("user").Where("id = ?", ownerID).Get(&owner)
	if err != nil {
		return fmt.Errorf("PrepareTokenIdentity: %w", err)
	}
	if identity == nil {
		if has && owner.Type == botUserType {
			return util.NewInvalidArgumentErrorf("a token for a bot account must name the agent and the person responsible for it")
		}
		return nil
	}
	if !has {
		return errInvalidSponsor
	}
	if owner.Type == botUserType && identity.Sponsor != "" {
		if owner, err = getSponsor(ctx, identity.Sponsor); err != nil {
			return err
		}
	}
	if !owner.canAnswer() {
		return errInvalidSponsor
	}
	if identity.Sponsor != "" && !strings.EqualFold(identity.Sponsor, owner.Name) {
		return util.NewInvalidArgumentErrorf("responsible person must be the token owner or be named by a bot account")
	}
	identity.Sponsor = owner.Name
	return nil
}

func InsertTokenIdentity(ctx context.Context, id, ownerID int64, identity *api.AgentIdentity) error {
	if err := PrepareTokenIdentity(ctx, ownerID, identity); err != nil || identity == nil {
		return err
	}
	sponsor, err := getSponsor(ctx, identity.Sponsor)
	if err != nil {
		return err
	}
	return db.Insert(ctx, &TokenIdentity{TokenID: id, Agent: identity.Agent, TaskURL: identity.TaskURL, Sponsor: identity.Sponsor, SponsorID: sponsor.ID, Model: identity.Model, Harness: identity.Harness, ApprovesAsOwner: identity.ApprovesAsOwner})
}

func GetTokenIdentity(ctx context.Context, id int64) (*api.AgentIdentity, error) {
	var identity TokenIdentity
	has, err := db.GetEngine(ctx).ID(id).Get(&identity)
	if err != nil || !has {
		return nil, err
	}
	return &api.AgentIdentity{Agent: identity.Agent, TaskURL: identity.TaskURL, Sponsor: identity.Sponsor, Model: identity.Model, Harness: identity.Harness, ApprovesAsOwner: identity.ApprovesAsOwner}, nil // legacy sponsors may not name an existing user
}

// FindUnansweredTokens returns the tokens of bots whose responsible person can't sign in any more
func FindUnansweredTokens(ctx context.Context, tokenIDs ...int64) (ids []int64, err error) {
	err = db.GetEngine(ctx).Table("branchroom_token_identity").Cols("branchroom_token_identity.token_id").
		Join("INNER", "access_token", "access_token.id = branchroom_token_identity.token_id").
		Join("INNER", []string{"user", "bot"}, "bot.id = access_token.uid").
		Join("LEFT", []string{"user", "sponsor"}, "sponsor.id = branchroom_token_identity.sponsor_id").
		In("branchroom_token_identity.token_id", tokenIDs).
		And("bot.type = ? AND branchroom_token_identity.sponsor_id <> 0", botUserType).
		And("(sponsor.id IS NULL OR sponsor.is_active = ? OR sponsor.prohibit_login = ? OR sponsor.type <> ?)", false, true, individualUserType).
		Find(&ids)
	return ids, err
}

// SetTokenSponsor makes someone else responsible for the token of a bot
func SetTokenSponsor(ctx context.Context, tokenID int64, name string) (string, error) {
	sponsor, err := getSponsor(ctx, name)
	if err != nil {
		return "", err
	}
	affected, err := db.GetEngine(ctx).ID(tokenID).Cols("sponsor", "sponsor_id").Update(&TokenIdentity{Sponsor: sponsor.Name, SponsorID: sponsor.ID})
	if err != nil || affected > 0 {
		return sponsor.Name, err
	}
	if has, err := db.GetEngine(ctx).ID(tokenID).Exist(new(TokenIdentity)); err != nil || has {
		return sponsor.Name, err // MySQL doesn't count a row that already had these values
	}
	return "", util.NewNotExistErrorf("the token names no agent")
}

// UpdateSponsorName follows a renamed account
func UpdateSponsorName(ctx context.Context, userID int64, name string) error {
	_, err := db.GetEngine(ctx).Where("sponsor_id = ?", userID).Cols("sponsor").Update(&TokenIdentity{Sponsor: name})
	return err
}

func ForgetSponsor(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Where("sponsor_id = ?", userID).Cols("sponsor_id").Update(&TokenIdentity{SponsorID: SponsorGone})
	return err
}

type AgentAction struct {
	ID       int64  `xorm:"pk autoincr" json:"id"`
	Kind     string `xorm:"VARCHAR(16) UNIQUE(target)" json:"kind"`
	TargetID int64  `xorm:"UNIQUE(target)" json:"target_id"`
	TokenID  int64  `json:"token_id"`
	Agent    string `xorm:"VARCHAR(255)" json:"agent"`
	TaskURL  string `xorm:"TEXT" json:"task_url"`
	Sponsor  string `xorm:"VARCHAR(255)" json:"sponsor"`
	Model    string `xorm:"VARCHAR(255)" json:"model"`
	Harness  string `xorm:"VARCHAR(255)" json:"harness"`
	// a review the agent made as the token owner, so it is the owner's own decision
	AsOwner bool `xorm:"NOT NULL DEFAULT false" json:"as_owner"`
}

func (AgentAction) TableName() string { return "branchroom_agent_action" }

// CredentialIdentity returns the agent identity behind the credential, or nil when it is not an agent token
func CredentialIdentity(ctx context.Context, credential string) (int64, *api.AgentIdentity, error) {
	idText, ok := strings.CutPrefix(credential, "access-token:")
	if !ok {
		return 0, nil, nil
	}
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil {
		return 0, nil, err
	}
	identity, err := GetTokenIdentity(ctx, id)
	return id, identity, err
}

func RecordAgentAction(ctx context.Context, credential, kind string, targetID int64) error {
	return recordAgentAction(ctx, credential, kind, targetID, false)
}

// RecordAgentReview credits a review. asOwner marks an approval or change request the agent made as the token owner.
func RecordAgentReview(ctx context.Context, credential string, reviewID int64, asOwner bool) error {
	return recordAgentAction(ctx, credential, "review", reviewID, asOwner)
}

func recordAgentAction(ctx context.Context, credential, kind string, targetID int64, asOwner bool) error {
	id, identity, err := CredentialIdentity(ctx, credential)
	if err != nil || identity == nil {
		return err
	}
	return db.Insert(ctx, &AgentAction{Kind: kind, TargetID: targetID, TokenID: id, Agent: identity.Agent, TaskURL: identity.TaskURL, Sponsor: identity.Sponsor, Model: identity.Model, Harness: identity.Harness, AsOwner: asOwner})
}

// delete the links before their targets disappear and a restore can reuse the IDs
func DeleteAgentActionsOfRepo(ctx context.Context, repoID int64) error {
	issues := builder.Select("id").From("issue").Where(builder.Eq{"repo_id": repoID})
	for _, target := range []struct {
		kind string
		ids  *builder.Builder
	}{
		{"issue", issues},
		{"comment", builder.Select("id").From("comment").Where(builder.In("issue_id", issues))},
		{"review", builder.Select("id").From("review").Where(builder.In("issue_id", issues))},
		{"receive", builder.Select("id").From("branchroom_receive_session").Where(builder.Eq{"repo_id": repoID})},
	} {
		if _, err := db.GetEngine(ctx).Where("kind = ?", target.kind).In("target_id", target.ids).Delete(new(AgentAction)); err != nil {
			return err
		}
	}
	return nil
}

func (a *AgentAction) identity() *api.AgentIdentity {
	return &api.AgentIdentity{Agent: a.Agent, TaskURL: a.TaskURL, Sponsor: a.Sponsor, Model: a.Model, Harness: a.Harness, ApprovesAsOwner: a.AsOwner}
}

func GetAgentAction(ctx context.Context, kind string, targetID int64) (*api.AgentIdentity, error) {
	var action AgentAction
	has, err := db.GetEngine(ctx).Where("kind = ? AND target_id = ?", kind, targetID).Get(&action)
	if err != nil || !has {
		return nil, err
	}
	return action.identity(), nil
}

// IsIssueOpenedBy reports whether the issue or pull request was opened with this agent credential
func IsIssueOpenedBy(ctx context.Context, issueID int64, credential string) (bool, error) {
	id, identity, err := CredentialIdentity(ctx, credential)
	if err != nil || identity == nil {
		return false, err
	}
	return db.GetEngine(ctx).Exist(&AgentAction{Kind: "issue", TargetID: issueID, TokenID: id})
}

func GetAgentActions(ctx context.Context, kind string, targetIDs []int64) (map[int64]*api.AgentIdentity, error) {
	identities := make(map[int64]*api.AgentIdentity)
	err := db.QueryAndProcessByChunk(targetIDs, func(chunk []int64) (out []*AgentAction, err error) {
		err = db.GetEngine(ctx).Where("kind = ?", kind).In("target_id", chunk).Find(&out)
		return out, err
	}, func(action *AgentAction) error {
		identities[action.TargetID] = action.identity()
		return nil
	})
	return identities, err
}

type PushReceipt struct {
	ID          int64  `xorm:"pk autoincr"`
	RepoID      int64  `xorm:"INDEX(commit) NOT NULL"`
	Ref         string `xorm:"VARCHAR(255)"`
	OldSHA      string `xorm:"VARCHAR(64)"`
	NewSHA      string `xorm:"VARCHAR(64) INDEX(commit)"`
	TokenID     int64
	Agent       string             `xorm:"VARCHAR(255)"`
	TaskURL     string             `xorm:"TEXT"`
	Sponsor     string             `xorm:"VARCHAR(255)"`
	Model       string             `xorm:"VARCHAR(255)"`
	Harness     string             `xorm:"VARCHAR(255)"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (PushReceipt) TableName() string { return "branchroom_push_receipt" }

func (r *PushReceipt) Identity() *api.AgentIdentity {
	return &api.AgentIdentity{Agent: r.Agent, TaskURL: r.TaskURL, Sponsor: r.Sponsor, Model: r.Model, Harness: r.Harness}
}

// RecordPushReceipt returns nil when the push was not made with an agent token
func RecordPushReceipt(ctx context.Context, credential string, repoID int64, ref, oldSHA, newSHA string) (*PushReceipt, error) {
	credential, _, _ = strings.Cut(credential, "|")
	text, ok := strings.CutPrefix(credential, "access-token:")
	if !ok {
		return nil, nil //nolint:nilnil // not an agent push
	}
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return nil, err
	}
	identity, err := GetTokenIdentity(ctx, id)
	if err != nil || identity == nil {
		return nil, err
	}
	receipt := &PushReceipt{RepoID: repoID, Ref: ref, OldSHA: oldSHA, NewSHA: newSHA, TokenID: id, Agent: identity.Agent, TaskURL: identity.TaskURL, Sponsor: identity.Sponsor, Model: identity.Model, Harness: identity.Harness}
	return receipt, db.Insert(ctx, receipt)
}

func init() {
	db.RegisterModel(new(TokenIdentity))
	db.RegisterModel(new(AgentAction))
	db.RegisterModel(new(PushReceipt))
}
