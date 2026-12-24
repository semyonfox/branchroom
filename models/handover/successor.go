// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package handover

import (
	"context"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

const (
	// ClaimWait is how long an owner has to object
	ClaimWait = 30 * 24 * time.Hour
	// NoticeInterval is how often the owner hears about an open claim
	NoticeInterval = 7 * 24 * time.Hour
	// ObjectionBlock is how long an objection keeps the same successor from asking again
	ObjectionBlock = 90 * 24 * time.Hour
)

// Successor is who an account wants to carry on with its repositories. There is one row per owner, so two claims can't be open at once
type Successor struct {
	ID             int64 `xorm:"pk autoincr"`
	OwnerID        int64 `xorm:"UNIQUE NOT NULL"`
	SuccessorID    int64 `xorm:"INDEX NOT NULL"` // a person or an organisation
	IncludePrivate bool  `xorm:"NOT NULL DEFAULT false"`

	CreatedUnix  timeutil.TimeStamp `xorm:"created NOT NULL"`
	AcceptedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	// no claim before this time, after an objection, a refusal or a withdrawal
	BlockedUntilUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`

	// the rest belongs to the open claim, all 0 without one
	ClaimedUnix     timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
	ClaimedByID     int64              `xorm:"NOT NULL DEFAULT 0"`
	Reason          string             `xorm:"TEXT"`
	OwnerSeenUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Notices         int                `xorm:"NOT NULL DEFAULT 0"`
	LastNoticeUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	AdminNoticeUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	ApprovedUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // repositories are moving, or some could not
	ApprovedByID    int64              `xorm:"NOT NULL DEFAULT 0"`
	ObjectToken     string             `xorm:"VARCHAR(64) INDEX"` // lets an owner who can't sign in object from the mail
}

func (Successor) TableName() string { return "account_successor" }

func init() {
	db.RegisterModel(new(Successor))
}

var claimColumns = []string{"claimed_unix", "claimed_by_id", "reason", "owner_seen_unix", "notices", "last_notice_unix", "admin_notice_unix", "approved_unix", "approved_by_id", "object_token"}

func (s *Successor) IsAccepted() bool { return s.AcceptedUnix > 0 }
func (s *Successor) IsClaimed() bool  { return s.ClaimedUnix > 0 }
func (s *Successor) IsApproved() bool { return s.ApprovedUnix > 0 }

// ReadyUnix is when an administrator may decide. An owner who still opens pages starts the wait again
func (s *Successor) ReadyUnix() timeutil.TimeStamp {
	return max(s.ClaimedUnix, s.OwnerSeenUnix).AddDuration(ClaimWait)
}

func (s *Successor) IsReady() bool {
	return s.IsClaimed() && s.ReadyUnix() <= timeutil.TimeStampNow()
}

func (s *Successor) IsBlocked() bool {
	return s.BlockedUntilUnix > timeutil.TimeStampNow()
}

func getSuccessor(ctx context.Context, cond builder.Cond) (*Successor, error) {
	s, has, err := db.Get[Successor](ctx, cond)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.NewNotExistErrorf("no successor")
	}
	return s, nil
}

func GetSuccessorOfOwner(ctx context.Context, ownerID int64) (*Successor, error) {
	return getSuccessor(ctx, builder.Eq{"owner_id": ownerID})
}

func GetClaimByToken(ctx context.Context, token string) (*Successor, error) {
	if token == "" {
		return nil, util.NewNotExistErrorf("no open claim")
	}
	return getSuccessor(ctx, builder.Eq{"object_token": token}.And(builder.Gt{"claimed_unix": 0}))
}

func FindNamedBy(ctx context.Context, successorIDs []int64) (out []*Successor, err error) {
	err = db.GetEngine(ctx).In("successor_id", successorIDs).Asc("id").Find(&out)
	return out, err
}

func FindClaims(ctx context.Context) (out []*Successor, err error) {
	err = db.GetEngine(ctx).Where("claimed_unix > 0").Asc("claimed_unix").Find(&out)
	return out, err
}

// Name replaces whoever was named before, which also ends their claim
func Name(ctx context.Context, ownerID, successorID int64, includePrivate bool) (*Successor, error) {
	s := &Successor{OwnerID: ownerID, SuccessorID: successorID, IncludePrivate: includePrivate}
	return s, db.WithTx(ctx, func(ctx context.Context) error {
		if err := db.DeleteBeans(ctx, &Successor{OwnerID: ownerID}); err != nil {
			return err
		}
		return db.Insert(ctx, s)
	})
}

func SetIncludePrivate(ctx context.Context, ownerID int64, include bool) error {
	_, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Cols("include_private").Update(&Successor{IncludePrivate: include})
	return err
}

// Remove ends the relation. It reports false when it had changed in the meantime
func Remove(ctx context.Context, s *Successor) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ?", s.ID).Delete(new(Successor))
	return n > 0, err
}

// update writes the columns only while the row is still in the state it was read in
func (s *Successor) update(ctx context.Context, next *Successor, cond builder.Cond, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": s.ID, "claimed_unix": s.ClaimedUnix, "accepted_unix": s.AcceptedUnix}.And(cond)).Cols(cols...).Update(next)
	return n > 0, err
}

func (s *Successor) Accept(ctx context.Context) (bool, error) {
	return s.update(ctx, &Successor{AcceptedUnix: timeutil.TimeStampNow()}, builder.Eq{"accepted_unix": 0}, "accepted_unix")
}

// Claim opens a claim and counts its first notice. The returned row holds the token for the first notice
func (s *Successor) Claim(ctx context.Context, doerID int64, reason string) (*Successor, bool, error) {
	now := timeutil.TimeStampNow()
	claim := *s
	claim.ClaimedUnix, claim.ClaimedByID, claim.Reason, claim.ObjectToken = now, doerID, reason, util.CryptoRandomString(40)
	claim.Notices, claim.LastNoticeUnix = 1, now
	claim.OwnerSeenUnix, claim.AdminNoticeUnix, claim.ApprovedUnix, claim.ApprovedByID = 0, 0, 0, 0
	ok, err := s.update(ctx, &claim, builder.Eq{"claimed_unix": 0}.And(builder.Gt{"accepted_unix": 0}).And(builder.Lte{"blocked_until_unix": now}), claimColumns...)
	return &claim, ok, err
}

// EndClaim closes the claim. The same successor can't ask again until block is over
func (s *Successor) EndClaim(ctx context.Context, block time.Duration) (bool, error) {
	next := &Successor{BlockedUntilUnix: timeutil.TimeStampNow().AddDuration(block)}
	return s.update(ctx, next, builder.Gt{"claimed_unix": 0}, append(claimColumns, "blocked_until_unix")...)
}

// Approve starts the handover. It can be repeated for what could not move the first time
func (s *Successor) Approve(ctx context.Context, doerID int64) (bool, error) {
	// the owner may have opened a page since the row was read
	limit := timeutil.TimeStampNow().AddDuration(-ClaimWait)
	return s.update(ctx, &Successor{ApprovedUnix: timeutil.TimeStampNow(), ApprovedByID: doerID},
		builder.Gt{"claimed_unix": 0}.And(builder.Eq{"include_private": s.IncludePrivate}, builder.Lte{"claimed_unix": limit}, builder.Lte{"owner_seen_unix": limit}), "approved_unix", "approved_by_id")
}

// IsStillApproved is false as soon as the owner objects or changes what is included, someone withdraws or an account involved is deleted
func (s *Successor) IsStillApproved(ctx context.Context) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"id": s.ID, "claimed_unix": s.ClaimedUnix, "include_private": s.IncludePrivate}.And(builder.Gt{"approved_unix": 0})).Exist(new(Successor))
}

// SeeOwner notes that the owner is around, so administrators hear again once the new wait ends. Once an hour is precise enough for a wait of weeks
func (s *Successor) SeeOwner(ctx context.Context) error {
	now := timeutil.TimeStampNow()
	if s.OwnerSeenUnix > now.AddDuration(-time.Hour) {
		return nil
	}
	_, err := s.update(ctx, &Successor{OwnerSeenUnix: now}, builder.Gt{"claimed_unix": 0}, "owner_seen_unix", "admin_notice_unix")
	return err
}

// CountNotice reserves the next notice, so two servers don't send it twice
func (s *Successor) CountNotice(ctx context.Context) (bool, error) {
	return s.update(ctx, &Successor{Notices: s.Notices + 1, LastNoticeUnix: timeutil.TimeStampNow()}, builder.Eq{"notices": s.Notices}, "notices", "last_notice_unix")
}

func (s *Successor) CountAdminNotice(ctx context.Context) (bool, error) {
	return s.update(ctx, &Successor{AdminNoticeUnix: timeutil.TimeStampNow()}, builder.Eq{"admin_notice_unix": 0}, "admin_notice_unix")
}

// DeleteOfAccount forgets a deleted person or organisation on either side
func DeleteOfAccount(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).Where("owner_id = ? OR successor_id = ?", id, id).Delete(new(Successor))
	return err
}
