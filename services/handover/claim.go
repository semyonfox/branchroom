// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package handover

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	handover_model "gitea.dev/models/handover"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	"gitea.dev/services/mailer"
)

var (
	ErrInvalidSuccessor = util.NewInvalidArgumentErrorf("this account can't be a successor")
	ErrNotReady         = util.NewInvalidArgumentErrorf("the claim can't be decided yet")
	ErrChanged          = util.NewInvalidArgumentErrorf("this changed in the meantime")
	ErrInvolved         = util.NewPermissionDeniedErrorf("someone who is involved in a claim can't decide it")
)

const MaxReasonLength = 2000

// Relation is a successor row with the accounts it links
type Relation struct {
	*handover_model.Successor
	Owner    *user_model.User
	To       *user_model.User
	Claimant *user_model.User // nil without a claim, or once that account is deleted
}

func load(ctx context.Context, rows ...*handover_model.Successor) ([]*Relation, error) {
	ids := make([]int64, 0, len(rows)*3)
	for _, row := range rows {
		ids = append(ids, row.OwnerID, row.SuccessorID, row.ClaimedByID)
	}
	users, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	relations := make([]*Relation, 0, len(rows))
	for _, row := range rows {
		r := &Relation{Successor: row, Owner: users[row.OwnerID], To: users[row.SuccessorID], Claimant: users[row.ClaimedByID]}
		if r.Owner != nil && r.To != nil { // deleting an account deletes its rows
			relations = append(relations, r)
		}
	}
	return relations, nil
}

func loadOne(ctx context.Context, row *handover_model.Successor, err error) (*Relation, error) {
	if err != nil {
		return nil, err
	}
	relations, err := load(ctx, row)
	if err != nil {
		return nil, err
	} else if len(relations) == 0 {
		return nil, util.NewNotExistErrorf("no successor")
	}
	return relations[0], nil
}

func GetRelation(ctx context.Context, ownerID int64) (*Relation, error) {
	row, err := handover_model.GetSuccessorOfOwner(ctx, ownerID)
	return loadOne(ctx, row, err)
}

func GetRelationByToken(ctx context.Context, token string) (*Relation, error) {
	row, err := handover_model.GetClaimByToken(ctx, token)
	return loadOne(ctx, row, err)
}

func FindClaims(ctx context.Context) ([]*Relation, error) {
	rows, err := handover_model.FindClaims(ctx)
	if err != nil {
		return nil, err
	}
	return load(ctx, rows...)
}

// FindNamedBy lists who named the person, or an organisation the person owns
func FindNamedBy(ctx context.Context, doer *user_model.User) ([]*Relation, error) {
	ids := []int64{doer.ID}
	orgs, err := organization.GetUserOrganizations(ctx, doer.ID)
	if err != nil {
		return nil, err
	}
	for _, org := range orgs {
		if isOwner, err := organization.IsOrganizationOwner(ctx, org.ID, doer.ID); err != nil {
			return nil, err
		} else if isOwner {
			ids = append(ids, org.ID)
		}
	}
	rows, err := handover_model.FindNamedBy(ctx, ids)
	if err != nil {
		return nil, err
	}
	return load(ctx, rows...)
}

// ActsForSuccessor is true for the successor, and for every owner of a successor organisation
func (r *Relation) ActsForSuccessor(ctx context.Context, doer *user_model.User) (bool, error) {
	if r.To.IsOrganization() {
		return organization.IsOrganizationOwner(ctx, r.To.ID, doer.ID)
	}
	return r.To.ID == doer.ID, nil
}

func (r *Relation) checkSide(ctx context.Context, doer *user_model.User) error {
	if ok, err := r.ActsForSuccessor(ctx, doer); err != nil {
		return err
	} else if !ok {
		return util.NewNotExistErrorf("no successor") // others must not learn who named whom
	}
	return nil
}

func canSucceed(ctx context.Context, owner, to *user_model.User) error {
	if user_model.IsUserBlockedBy(ctx, owner, to.ID) || user_model.IsUserBlockedBy(ctx, to, owner.ID) {
		return ErrInvalidSuccessor
	}
	if ok, err := CanReceive(ctx, to, owner); err != nil {
		return err
	} else if !ok {
		return ErrInvalidSuccessor
	}
	return nil
}

// NameSuccessor asks someone to carry on with the owner's repositories
func NameSuccessor(ctx context.Context, owner *user_model.User, name string, includePrivate bool) error {
	to, err := user_model.GetUserByName(ctx, name)
	if errors.Is(err, util.ErrNotExist) || err == nil && !user_model.IsUserVisibleToViewer(ctx, to, owner) {
		return ErrInvalidSuccessor
	} else if err != nil {
		return err
	}
	if err := canSucceed(ctx, owner, to); err != nil {
		return err
	}
	if _, err := handover_model.Name(ctx, owner.ID, to.ID, includePrivate); err != nil {
		return err
	}
	audit.RecordAs(ctx, owner, audit_model.UserSuccessorName, owner, "successor", to.Name, "include_private", includePrivate)
	people, err := peopleOf(ctx, to)
	if err != nil {
		log.Error("NameSuccessor: %v", err) // the successor still finds it on the settings page
	}
	mailer.SendSuccessorNamed(owner, to, people)
	return nil
}

func SetIncludePrivate(ctx context.Context, owner *user_model.User, include bool) error {
	if err := handover_model.SetIncludePrivate(ctx, owner.ID, include); err != nil {
		return err
	}
	audit.RecordAs(ctx, owner, audit_model.UserSuccessorPrivate, owner, "include_private", include)
	return nil
}

// Remove ends the relation from either side, with any open claim
func Remove(ctx context.Context, doer *user_model.User, r *Relation) error {
	if doer.ID != r.OwnerID {
		if err := r.checkSide(ctx, doer); err != nil {
			return err
		}
	}
	if ok, err := handover_model.Remove(ctx, r.Successor); err != nil {
		return err
	} else if !ok {
		return ErrChanged
	}
	audit.RecordAs(ctx, doer, audit_model.UserSuccessorRemove, r.Owner, "successor", r.To.Name)
	return nil
}

func Accept(ctx context.Context, doer *user_model.User, r *Relation) error {
	if err := r.checkSide(ctx, doer); err != nil {
		return err
	}
	if err := canSucceed(ctx, r.Owner, r.To); err != nil {
		return err
	}
	if ok, err := r.Accept(ctx); err != nil {
		return err
	} else if !ok {
		return ErrChanged
	}
	audit.RecordAs(ctx, doer, audit_model.UserSuccessorAccept, r.Owner, "successor", r.To.Name)
	return nil
}

// Claim asks for the repositories. The owner hears about it at once and then every week
func Claim(ctx context.Context, doer *user_model.User, r *Relation, reason string) error {
	if err := r.checkSide(ctx, doer); err != nil {
		return err
	}
	if doer.ID == r.OwnerID {
		return ErrInvolved
	}
	if err := canSucceed(ctx, r.Owner, r.To); err != nil {
		return err
	}
	claim, ok, err := r.Claim(ctx, doer.ID, util.EllipsisDisplayString(strings.TrimSpace(reason), MaxReasonLength))
	if err != nil {
		return err
	} else if !ok {
		return ErrChanged
	}
	r.Successor, r.Claimant = claim, doer
	audit.RecordAs(ctx, doer, audit_model.UserSuccessorClaim, r.Owner, "successor", r.To.Name)
	notifyOwner(ctx, r)
	return nil
}

// ownerEmails also has the primary address, which stays unconfirmed when an administrator activated the account
func ownerEmails(ctx context.Context, owner *user_model.User) ([]string, error) {
	emails, err := user_model.GetActivatedEmailAddresses(ctx, owner.ID)
	if err != nil || slices.Contains(emails, owner.Email) {
		return emails, err
	}
	return append(emails, owner.Email), nil
}

func notifyOwner(ctx context.Context, r *Relation) {
	emails, err := ownerEmails(ctx, r.Owner)
	if err != nil {
		log.Error("notifyOwner %s: %v", r.Owner.Name, err)
		return
	}
	mailer.SendClaimNotice(r.Owner, r.To, emails, r.ObjectToken, r.ReadyUnix())
	audit.Record(ctx, audit_model.UserSuccessorNotice, r.Owner, "number", r.Notices, "addresses", len(emails))
}

func (r *Relation) endClaim(ctx context.Context, block time.Duration) error {
	if ok, err := r.EndClaim(ctx, block); err != nil {
		return err
	} else if !ok {
		return ErrChanged
	}
	return nil
}

// WithdrawClaim keeps the successor. The pause stops a loop of claims from flooding the owner
func WithdrawClaim(ctx context.Context, doer *user_model.User, r *Relation) error {
	if err := r.checkSide(ctx, doer); err != nil {
		return err
	}
	if err := r.endClaim(ctx, handover_model.NoticeInterval); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.UserSuccessorWithdraw, r.Owner, "successor", r.To.Name)
	return nil
}

// Object is the owner saying no, signed in or with the link from the mail
func Object(ctx context.Context, r *Relation, via string) error {
	if err := r.endClaim(ctx, handover_model.ObjectionBlock); err != nil {
		return err
	}
	audit.RecordAs(ctx, r.Owner, audit_model.UserSuccessorObject, r.Owner, "successor", r.To.Name, "via", via)
	mailer.SendClaimEnded(r.Owner, r.Claimant, true)
	return nil
}

// CanDecide keeps everyone who gains from a claim away from the decision
func CanDecide(ctx context.Context, doer *user_model.User, r *Relation) (bool, error) {
	if !doer.IsAdmin || doer.ID == r.ClaimedByID {
		return false, nil
	}
	involved, err := r.ActsForSuccessor(ctx, doer)
	return !involved, err
}

func checkDecider(ctx context.Context, doer *user_model.User, r *Relation) error {
	if ok, err := CanDecide(ctx, doer, r); err != nil {
		return err
	} else if !ok {
		return ErrInvolved
	}
	return nil
}

func Refuse(ctx context.Context, doer *user_model.User, r *Relation) error {
	if err := checkDecider(ctx, doer, r); err != nil {
		return err
	}
	if err := r.endClaim(ctx, handover_model.NoticeInterval); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.UserSuccessorRefuse, r.Owner, "successor", r.To.Name)
	mailer.SendClaimEnded(r.Owner, r.Claimant, false)
	return nil
}

// Approve moves the repositories. The claim stays open while some could not move, so it can be repeated
func Approve(ctx context.Context, doer *user_model.User, r *Relation, retireWorkspaces bool) (moved int, left []LeftRepository, err error) {
	if err := checkDecider(ctx, doer, r); err != nil {
		return 0, nil, err
	}
	releaser, err := globallock.Lock(ctx, fmt.Sprintf("handover_%d", r.ID))
	if err != nil {
		return 0, nil, fmt.Errorf("Approve: %w", err)
	}
	defer releaser()
	if err := canSucceed(ctx, r.Owner, r.To); err != nil {
		return 0, nil, err
	}
	if ok, err := r.Approve(ctx, doer.ID); err != nil {
		return 0, nil, err
	} else if !ok {
		return 0, nil, ErrNotReady
	}
	audit.RecordAs(ctx, doer, audit_model.UserSuccessorApprove, r.Owner, "successor", r.To.Name)
	moved, all, err := MoveRepositories(ctx, doer, r.Owner, r.To, MoveOptions{
		IncludePrivate:   r.IncludePrivate,
		RetireWorkspaces: retireWorkspaces,
		Check: func(ctx context.Context) error {
			if ok, err := r.IsStillApproved(ctx); err != nil {
				return err
			} else if !ok {
				return ErrChanged
			}
			return nil
		},
	})
	for _, l := range all {
		if l.Reason != ReasonPrivate { // the owner kept these, so they don't hold the claim open
			left = append(left, l)
		}
	}
	if err != nil {
		return moved, left, err
	}
	if len(left) > 0 {
		return moved, left, nil
	}
	if err := r.endClaim(ctx, 0); err != nil {
		return moved, left, err
	}
	audit.RecordAs(ctx, doer, audit_model.UserSuccessorDone, r.Owner, "successor", r.To.Name)
	emails, err := ownerEmails(ctx, r.Owner)
	if err != nil {
		return moved, left, err
	}
	mailer.SendHandoverDone(ctx, r.Owner, r.To, r.Claimant, emails)
	return moved, left, nil
}

// SendDueNotices reminds owners every week, and tells administrators once a claim can be decided
func SendDueNotices(ctx context.Context) error {
	claims, err := FindClaims(ctx)
	if err != nil {
		return err
	}
	now := timeutil.TimeStampNow()
	for _, r := range claims {
		if r.LastNoticeUnix.AddDuration(handover_model.NoticeInterval) <= now {
			if ok, err := r.CountNotice(ctx); err != nil {
				return err
			} else if ok {
				r.Notices++
				notifyOwner(ctx, r)
			}
		}
		if r.IsReady() && r.AdminNoticeUnix == 0 {
			if ok, err := r.CountAdminNotice(ctx); err != nil {
				return err
			} else if ok {
				admins, err := user_model.GetActiveAdmins(ctx)
				if err != nil {
					return err
				}
				mailer.SendClaimReady(r.Owner, r.To, admins)
			}
		}
	}
	return nil
}

func peopleOf(ctx context.Context, u *user_model.User) ([]*user_model.User, error) {
	if !u.IsOrganization() {
		return []*user_model.User{u}, nil
	}
	owners, err := organization.GetOwnerTeam(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	return organization.GetTeamMembers(ctx, &organization.SearchMembersOptions{TeamID: owners.ID})
}

// DependsOnOnePerson reports whether nobody could carry on with a personal repository
func DependsOnOnePerson(ctx context.Context, repo *repo_model.Repository) (bool, error) {
	if repo.Owner.IsOrganization() {
		return false, nil // the organisation's own settings say so
	}
	if s, err := handover_model.GetSuccessorOfOwner(ctx, repo.OwnerID); err == nil {
		if s.IsAccepted() && (s.IncludePrivate || !IsPrivate(repo.Owner, repo)) {
			return false, nil
		}
	} else if !errors.Is(err, util.ErrNotExist) {
		return false, err
	}
	others, err := db.GetEngine(ctx).Table("collaboration").Join("INNER", "`user`", "`user`.id = collaboration.user_id").
		Where("collaboration.repo_id = ? AND collaboration.mode >= ?", repo.ID, perm.AccessModeAdmin).And(usableAccountCond()).Exist()
	return !others, err
}
