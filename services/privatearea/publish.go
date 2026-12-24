// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	audit_model "gitea.dev/models/audit"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	branchroom_service "gitea.dev/services/branchroom"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
)

// ProblemPrefix starts every locale key in Publishing.Problem.
const ProblemPrefix = "repo.private.publish_"

// NeedPrefix starts the locale key of each of Publishing.Needs.
const NeedPrefix = "repo.private.publish_needs."

// Publishing is a private pull request on its way to the public default branch.
type Publishing struct {
	Pull       *issues_model.PullRequest
	Area       *branchroom_model.Area
	Parent     *repo_model.Repository
	Hidden     *repo_model.Repository
	Candidate  *branchroom_model.AreaPublication // nil until one was prepared
	Checks     []*git_model.CommitStatus
	Missing    []string // required checks that haven't reported
	Problem    string   // why the candidate can't be published, a locale key
	Needs      []string // what the rule of the public branch still asks for, each a suffix of NeedPrefix
	CanPublish bool
	Unfinished bool // the commit is public already, publishing again only records it
}

// GetPublishing returns not exist for anyone outside the area.
func GetPublishing(ctx context.Context, hidden *repo_model.Repository, doer *user_model.User, pullIndex int64) (*Publishing, error) {
	info, err := hidden.PrivateArea(ctx)
	if err != nil {
		return nil, err
	}
	if info == nil || info.Kind != branchroom_model.AreaKindBranch || !setting.Branchroom.PrivateAreas {
		return nil, util.NewNotExistErrorf("private pull request does not exist")
	}
	role, err := branchroom_model.GetAreaRole(ctx, info.ScopeID, doer.ID, timeutil.TimeStampNow())
	if err != nil {
		return nil, err
	}
	pr, err := issues_model.GetPullRequestByIndex(ctx, hidden.ID, pullIndex)
	if err != nil {
		return nil, err
	}
	// a merged one keeps the branch it went to when the default branch changes, and may still have to be recorded as published
	if role == "" || !pr.HasMerged && pr.BaseBranch != info.Parent.DefaultBranch || pr.HeadRepoID != hidden.ID {
		return nil, util.NewNotExistErrorf("private pull request does not exist")
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, err
	}
	if err := pr.Issue.LoadPoster(ctx); err != nil {
		return nil, err
	}
	pr.BaseRepo, pr.HeadRepo, pr.Issue.Repo = hidden, hidden, hidden
	publishing := &Publishing{Pull: pr, Area: info.Area, Parent: info.Parent, Hidden: hidden, CanPublish: role == branchroom_model.AreaRolePublish}
	publishing.Candidate, err = branchroom_model.GetLatestAreaPublication(ctx, info.ID, pr.ID)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		return nil, err
	}
	if publishing.Candidate != nil {
		if err := publishing.inspect(ctx); err != nil {
			return nil, err
		}
	}
	return publishing, publishing.loadNeeds(ctx, doer)
}

// loadNeeds also answers before a commit was made, so nobody waits for its tests only to be refused.
func (p *Publishing) loadNeeds(ctx context.Context, doer *user_model.User) error {
	if !p.CanPublish || p.Pull.HasMerged || p.Pull.Issue.IsClosed || p.Candidate != nil && p.Candidate.PublishedUnix != 0 || p.Unfinished {
		return nil
	}
	head, err := p.headID(ctx)
	if errors.Is(err, util.ErrInvalidArgument) { // the branch is gone
		return nil
	} else if err != nil {
		return err
	}
	var target, commit string
	if p.Candidate != nil && p.Candidate.HeadSHA == head {
		target, commit = p.Candidate.TargetSHA, p.Candidate.CandidateSHA
	}
	p.Needs, err = pull_service.PublicationNeeds(ctx, p.Parent, p.Pull, doer, head, target, commit)
	return err
}

// Publishers names the people who may publish.
func (p *Publishing) Publishers(ctx context.Context) ([]string, error) {
	members, err := branchroom_model.FindAreaMembers(ctx, p.Area.ScopeID, timeutil.TimeStampNow())
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, member := range members {
		if member.Role == branchroom_model.AreaRolePublish {
			ids = append(ids, member.UserID)
		}
	}
	users, err := user_model.GetUsersByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(users))
	for i, user := range users {
		names[i] = user.GetDisplayName()
	}
	return names, nil
}

func refID(ctx context.Context, repo *repo_model.Repository, ref string) (string, error) {
	refs, err := listRefs(ctx, repo, ref)
	if err != nil {
		return "", err
	}
	if refs[ref] == "" {
		return "", util.NewInvalidArgumentErrorf("The branch does not exist any more.")
	}
	return refs[ref], nil
}

func (p *Publishing) headID(ctx context.Context) (string, error) {
	return refID(ctx, p.Hidden, git.BranchPrefix+p.Pull.HeadBranch)
}

func (p *Publishing) targetID(ctx context.Context) (string, error) {
	return refID(ctx, p.Parent, git.BranchPrefix+p.Pull.BaseBranch)
}

func (p *Publishing) inspect(ctx context.Context) error {
	if p.Candidate.PublishedUnix != 0 {
		return nil
	}
	if p.Candidate.PublisherID != 0 { // the push went through and something after it failed, only Publish can finish that
		if landed, err := isPublic(ctx, p.Parent, p.Candidate); err != nil || landed {
			p.Unfinished = landed
			return err
		}
	}
	if p.Pull.HasMerged || p.Pull.Issue.IsClosed {
		p.Problem = ProblemPrefix + "closed"
		return nil
	}
	if p.Parent.IsArchived {
		p.Problem = ProblemPrefix + "archived"
		return nil
	}
	target, err := p.targetID(ctx)
	if err != nil {
		return err
	}
	if target != p.Candidate.TargetSHA || p.Pull.BaseBranch != p.Candidate.TargetBranch {
		p.Problem = ProblemPrefix + "target_moved"
		return nil
	}
	head, err := p.headID(ctx)
	if err != nil {
		return err
	}
	if head != p.Candidate.HeadSHA {
		p.Problem = ProblemPrefix + "head_moved"
		return nil
	}

	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, p.Parent.ID, p.Pull.BaseBranch)
	if err != nil {
		return err
	}
	required, err := pull_service.EffectiveRequiredContexts(ctx, p.Parent, rule)
	if err != nil {
		return err
	}
	required = pull_service.MergeQueueRequiredContexts(required)
	if p.Checks, err = pull_service.GetLatestPullCommitStatuses(ctx, p.Hidden.ID, p.Candidate.CandidateSHA); err != nil {
		return err
	}
	if len(p.Checks) == 0 {
		p.Problem = ProblemPrefix + "no_tests"
		p.Missing = required
		return nil
	}
	for _, name := range required {
		matches := pull_service.RequiredContextMatcher(name)
		found := false
		for _, status := range p.Checks {
			found = found || matches(status.Context)
		}
		if !found {
			p.Missing = append(p.Missing, name)
		}
	}
	// every check has to pass, not only the required ones: this is the last look before the commit is public
	state := pull_service.MergeRequiredContextsCommitStatus(p.Checks, nil)
	switch {
	case state.IsFailure() || state.IsError():
		p.Problem = ProblemPrefix + "tests_failed"
	case !state.IsSuccess() || len(p.Missing) > 0:
		p.Problem = ProblemPrefix + "tests_running"
	}
	return nil
}

// SuggestedMessage is the message of the current candidate, or one made from the pull request.
func (p *Publishing) SuggestedMessage(ctx context.Context) (string, error) {
	if p.Candidate != nil {
		return p.Candidate.Message, nil
	}
	trailers, err := pull_service.DefaultSquashTrailers(ctx, p.Pull)
	if err != nil {
		return "", err
	}
	if trailers == "" {
		return p.Pull.Issue.Title, nil
	}
	return p.Pull.Issue.Title + "\n\n" + trailers, nil
}

func (p *Publishing) checkMessage(message string) error {
	if message == "" {
		return util.NewInvalidArgumentErrorf("Write the commit message everyone will see.")
	}
	lower := strings.ToLower(message)
	for _, name := range []string{repo_model.PrivateAreaOwner, p.Hidden.LowerName, strings.ToLower(p.Pull.HeadBranch), "private/" + strings.ToLower(p.Area.Name)} {
		if strings.Contains(lower, name) {
			return util.NewInvalidArgumentErrorf("The message mentions %q, which only people in the private area know. Take it out.", name)
		}
	}
	return nil
}

// Prepare makes the commit that would become public and starts the tests on it.
func (p *Publishing) Prepare(ctx context.Context, doer *user_model.User, message string) error {
	message = strings.TrimSpace(strings.ReplaceAll(message, "\r\n", "\n"))
	if err := p.checkMessage(message); err != nil {
		return err
	}
	if !p.CanPublish {
		return util.NewPermissionDeniedErrorf("only someone who may publish can do this")
	}
	if p.Pull.HasMerged || p.Pull.Issue.IsClosed {
		return util.NewInvalidArgumentErrorf("This pull request is closed.")
	}
	if p.Parent.IsArchived {
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, ProblemPrefix+"archived")
	}
	return globallock.LockAndDo(ctx, branchroom_service.PublishLockKey(p.Parent.ID), func(ctx context.Context) error {
		if err := dropAbandonedClaims(ctx, p.Parent); err != nil {
			return err
		}
		latest, err := branchroom_model.GetLatestAreaPublication(ctx, p.Area.ID, p.Pull.ID)
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
		if latest != nil && latest.PublisherID != 0 {
			if landed, err := isPublic(ctx, p.Parent, latest); err != nil {
				return err
			} else if landed {
				return util.NewInvalidArgumentErrorf("This pull request is being published already. Use Publish again to finish it.")
			}
		}
		if err := SyncPublic(ctx, p.Parent, p.Area); err != nil {
			return err
		}
		target, err := p.targetID(ctx)
		if err != nil {
			return err
		}
		head, err := p.headID(ctx)
		if err != nil {
			return err
		}
		ref := git.BranchPrefix + "publish/" + strconv.FormatInt(p.Pull.Index, 10)
		commitID, err := pull_service.CreateSquashCandidate(ctx, p.Pull, doer, head, target, message, ref)
		if err != nil {
			return err
		}
		if err := db.Insert(ctx, &branchroom_model.AreaPublication{
			AreaID: p.Area.ID, PullID: p.Pull.ID, TargetBranch: p.Pull.BaseBranch, TargetSHA: target, HeadSHA: head, CandidateSHA: commitID, Message: message, CreatedByID: doer.ID,
		}); err != nil {
			return err
		}
		// workflows see the same event as for a merge queue: this is the commit about to land
		notify_service.MergeGroupChanged(ctx, doer, p.Hidden, &pull_model.MergeQueueEntry{
			RepoID: p.Hidden.ID, BaseBranch: p.Pull.BaseBranch, PullID: p.Pull.ID, HeadSHA: head, BaseSHA: target, GroupHeadSHA: commitID, GroupRef: ref,
		}, api.HookMergeGroupChecksRequested, "")
		return nil
	})
}

// dropAbandonedClaims needs the publish lock, which says that nobody is pushing any more: each claim is either public or it failed.
func dropAbandonedClaims(ctx context.Context, parent *repo_model.Repository) error {
	claimed, err := branchroom_model.FindClaimedAreaPublications(ctx, parent.ID)
	if err != nil {
		return err
	}
	for _, publication := range claimed {
		if landed, err := isPublic(ctx, parent, publication); err != nil {
			return err
		} else if landed {
			continue // its publisher still has to be recorded
		}
		if err := branchroom_model.SetAreaPublisher(ctx, publication, 0); err != nil {
			return err
		}
	}
	return nil
}

// isPublic reports whether the commit is on any public branch, the one it was pushed to may have been renamed since.
func isPublic(ctx context.Context, parent *repo_model.Repository, publication *branchroom_model.AreaPublication) (bool, error) {
	if err := gitcmd.NewCommand("cat-file", "-e").AddDynamicArguments(publication.CandidateSHA + "^{commit}").WithRepo(parent).RunWithStderr(ctx); err != nil {
		return false, nil //nolint:nilerr // the public repository doesn't have the commit
	}
	refs, _, err := gitcmd.NewCommand("for-each-ref", "--count=1").AddOptionValues("--contains", publication.CandidateSHA).AddArguments(git.BranchPrefix).WithRepo(parent).RunStdString(ctx)
	if err != nil {
		return false, fmt.Errorf("isPublic: %w", err)
	}
	return refs != "", nil
}

// Publish pushes exactly the tested commit as doer, so the public branch's own rules decide whether they may.
func (p *Publishing) Publish(ctx context.Context, doer *user_model.User, candidateID string) error {
	return globallock.LockAndDo(ctx, branchroom_service.PublishLockKey(p.Parent.ID), func(ctx context.Context) error {
		if err := dropAbandonedClaims(ctx, p.Parent); err != nil {
			return err
		}
		fresh, err := GetPublishing(ctx, p.Hidden, doer, p.Pull.Index)
		if err != nil {
			return err
		}
		*p = *fresh
		if !p.CanPublish {
			return util.NewPermissionDeniedErrorf("only someone who may publish can do this")
		}
		if p.Candidate == nil || p.Candidate.CandidateSHA != candidateID {
			return util.NewInvalidArgumentErrorf("Someone prepared a newer commit. Look at it before publishing.")
		}
		if p.Candidate.PublishedUnix != 0 {
			return nil
		}
		// a crash after the push must not strand a commit that is public already
		if landed, err := isPublic(ctx, p.Parent, p.Candidate); err != nil {
			return err
		} else if landed {
			return p.finish(ctx, doer)
		}
		if p.Problem != "" {
			return util.ErrorWrapTranslatable(util.ErrInvalidArgument, p.Problem)
		}
		if len(p.Needs) > 0 {
			return util.ErrorWrapTranslatable(util.ErrInvalidArgument, NeedPrefix+p.Needs[0])
		}
		if err := branchroom_model.SetAreaPublisher(ctx, p.Candidate, doer.ID); err != nil {
			return err
		}
		ref := git.BranchPrefix + p.Candidate.TargetBranch
		pushErr := git.PushFromLocal(graceful.GetManager().ShutdownContext(), gitrepo.RepoLocalPath(p.Hidden), p.Parent, git.PushOptions{
			FromCommit: p.Candidate.CandidateSHA, ToRefName: ref, ForceWithLease: ref + ":" + p.Candidate.TargetSHA, Env: repo_module.PushingEnvironment(doer, p.Parent),
		})
		ctx = context.WithoutCancel(ctx)
		if landed, err := isPublic(ctx, p.Parent, p.Candidate); err != nil {
			return err
		} else if landed {
			return p.finish(ctx, doer)
		}
		if err := branchroom_model.SetAreaPublisher(ctx, p.Candidate, 0); err != nil {
			return err
		}
		if rejected, ok := errors.AsType[*git.ErrPushRejected](pushErr); ok {
			return util.NewInvalidArgumentErrorf("%s refused the commit: %s", p.Candidate.TargetBranch, rejected.Message)
		}
		if target, err := p.targetID(ctx); err == nil && target != p.Candidate.TargetSHA {
			return util.ErrorWrapTranslatable(util.ErrInvalidArgument, ProblemPrefix+"target_moved")
		}
		return errors.Join(errors.New("Publish: the public branch did not take the commit"), pushErr)
	})
}

func (p *Publishing) finish(ctx context.Context, doer *user_model.User) (err error) {
	// only now, so that a refused commit leaves no private file in the public repository. Publishing again repeats it after a failure
	if setting.LFS.StartServer {
		if err := pull_service.LFSPush(ctx, p.Hidden, p.Candidate.CandidateSHA, p.Candidate.TargetSHA, &issues_model.PullRequest{HeadRepoID: p.Hidden.ID, HeadRepo: p.Hidden, BaseRepoID: p.Parent.ID, BaseRepo: p.Parent}); err != nil {
			return err
		}
	}
	if err := SyncPublic(ctx, p.Parent, p.Area); err != nil {
		return err
	}
	if p.Candidate.PublisherID != 0 && p.Candidate.PublisherID != doer.ID { // somebody else pushed it and didn't get to record it
		if doer, err = user_model.GetUserByID(ctx, p.Candidate.PublisherID); user_model.IsErrUserNotExist(err) {
			doer = user_model.NewGhostUser()
		} else if err != nil {
			return err
		}
	}
	if !p.Pull.HasMerged {
		if _, err := pull_service.MarkAsMerged(ctx, p.Pull, p.Candidate.CandidateSHA, timeutil.TimeStampNow(), doer, issues_model.PullRequestStatusManuallyMerged); err != nil {
			return err
		}
	}
	return db.WithTx(ctx, func(ctx context.Context) error { // last, everything before it can be repeated
		if err := branchroom_model.FinishAreaPublication(ctx, p.Candidate); err != nil {
			return err
		}
		return audit(ctx, p.Area, doer, branchroom_model.ActionPublish, "private_area_published", audit_model.PrivateAreaPublish, "pull_request", p.Pull.Index, "commit", p.Candidate.CandidateSHA)
	})
}
