// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	audit_model "gitea.dev/models/audit"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	pull_service "gitea.dev/services/pull"

	"github.com/google/go-github/v93/github"
)

var (
	ErrMergeWaiting  = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.waiting")
	ErrMergeNotReady = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.not_ready")
	ErrMergeMethod   = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.method")
	ErrMergeHead     = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.head")
	ErrNotOnGitHub   = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.not_on_github")
	errMergeOpen     = util.NewInvalidArgumentErrorf("GitHub is still working on a merge, wait until it is done")
)

const (
	unconfirmedAfter = 10 * 60      // a request without an answer that merged nothing by then never reached GitHub
	forgottenAfter   = 24 * 60 * 60 // GitHub keeps the result of a merge request this long
)

type MergeOptions struct {
	Method  repo_model.MergeStyle
	HeadSHA string // what the person saw
	Title   string
	Message string
	Below   bool // they know that GitHub also merges the layers below in a stack
}

// BelowInStack lists the unmerged pull requests GitHub merges together with this one, from the bottom
func BelowInStack(ctx context.Context, pr *issues_model.PullRequest) ([]*issues_model.PullRequest, error) {
	known, err := repo_model.GetGitHubPull(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	ids, err := repo_model.FindGitHubPullsBelow(ctx, known)
	if err != nil {
		return nil, err
	}
	below := make([]*issues_model.PullRequest, 0, len(ids))
	for _, id := range ids {
		layer, err := issues_model.GetPullRequestByID(ctx, id)
		if err != nil {
			return nil, err
		}
		below = append(below, layer)
	}
	return below, nil
}

// RequestMerge asks GitHub to merge as the person who pressed the button. GitHub decides and answers later,
// the pull request only counts as merged here once an import saw it merged there.
func RequestMerge(ctx context.Context, doer *user_model.User, perm access_model.Permission, pr *issues_model.PullRequest, opts MergeOptions) (*repo_model.GitHubMerge, error) {
	s, err := repo_model.GetGitHubSync(ctx, pr.BaseRepoID)
	if err != nil {
		return nil, err
	}
	if s == nil || s.Mode != repo_model.GitHubSyncWork {
		return nil, repo_model.ErrGitHubMerges
	}
	if allowedMerge, err := pull_service.IsUserAllowedToMerge(ctx, pr, perm, doer); err != nil {
		return nil, err
	} else if !allowedMerge {
		return nil, pull_service.ErrNoPermissionToMerge
	}
	account, err := repo_model.GetUsableGitHubAccount(ctx, doer.ID)
	if err != nil {
		return nil, err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return nil, err
	}
	method, ok := map[repo_model.MergeStyle]string{repo_model.MergeStyleMerge: "merge", repo_model.MergeStyleSquash: "squash", repo_model.MergeStyleRebase: "rebase"}[opts.Method]
	if !ok || !pr.BaseRepo.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig().IsMergeStyleAllowed(opts.Method) {
		return nil, ErrMergeMethod
	}

	client, err := accountClient(account)
	if err != nil {
		return nil, err
	}
	if _, _, err := openRepo(ctx, s, pr.BaseRepo, s.Mode); err != nil {
		return nil, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.failed", err.Error())
	}

	release, err := globallock.Lock(ctx, fmt.Sprintf("github_merge_%d", pr.BaseRepoID))
	if err != nil {
		return nil, err
	}
	defer release()
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, pr.BaseRepoID, repo_model.GitHubItemIssue, pr.IssueID)
	if err != nil {
		return nil, err
	} else if item == nil || item.RemoteID == 0 {
		return nil, ErrNotOnGitHub
	}
	below, err := BelowInStack(ctx, pr)
	if err != nil {
		return nil, err
	}
	if len(below) > 0 && !opts.Below {
		return nil, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.below", PullNumbers(below))
	}
	merges := make([]*repo_model.GitHubMerge, 0, len(below)+1)
	for _, layer := range append(below, pr) {
		readiness, err := pull_service.GetReadiness(ctx, layer)
		if err != nil {
			return nil, err
		}
		for _, blocker := range readiness.Blockers {
			switch blocker {
			case pull_service.BlockerGitHubNotReady: // this may be out of date, GitHub has the last word
			case pull_service.BlockerGitHubPending:
				return nil, ErrMergeWaiting
			default:
				return nil, ErrMergeNotReady
			}
		}
		if layer.ID == pr.ID && readiness.HeadSHA != opts.HeadSHA {
			return nil, ErrMergeHead
		}
		merges = append(merges, &repo_model.GitHubMerge{PullID: layer.ID, RepoID: pr.BaseRepoID, AskedPullID: pr.ID, DoerID: doer.ID, HeadSHA: readiness.HeadSHA, State: repo_model.GitHubMergeSending})
	}
	if err := repo_model.InsertGitHubMerges(ctx, merges); err != nil {
		return nil, err
	}
	merge := merges[len(merges)-1]

	req := github.PullRequestMergeAsyncRequest{MergeMethod: &method, MergeAction: new("default"), SHA: &opts.HeadSHA}
	if opts.Title != "" && method != "rebase" {
		req.CommitTitle, req.CommitMessage = &opts.Title, &opts.Message
	}
	ctx = context.WithoutCancel(ctx) // closing the page must not lose the answer
	result, _, err := client.PullRequests.MergeAsync(ctx, s.Owner, s.Name, int(item.RemoteID), req)
	merge.State, merge.UUID, merge.Message = mergeAnswer(result, err)
	for _, layer := range append(below, pr) {
		audit.RecordPullRequest(ctx, doer, audit_model.PullRequestGitHubMerge, layer)
	}
	if errors.Is(classify(err), ErrTokenRejected) {
		if err := repo_model.RejectGitHubAccount(ctx, account); err != nil {
			return nil, err
		}
	}
	if err := repo_model.UpdateGitHubMerge(ctx, pr.ID, merge.State, merge.UUID, merge.Message); err != nil {
		return nil, err
	}
	if merge.Waiting() {
		for _, wait := range []time.Duration{3, 10, 30, 60, 120} { // the webhook or the regular sync has the rest
			time.AfterFunc(wait*time.Second, func() { RequestSync(pr.BaseRepoID) })
		}
	}
	return merge, nil
}

// PullNumbers names pull requests for a message
func PullNumbers(pulls []*issues_model.PullRequest) string {
	numbers := make([]string, 0, len(pulls))
	for _, pr := range pulls {
		numbers = append(numbers, fmt.Sprintf("#%d", pr.Index))
	}
	return strings.Join(numbers, ", ")
}

// mergeAnswer reads what GitHub said to a merge request. When that is unknown the request counts as sent, it is never repeated.
func mergeAnswer(result *github.PullRequestMergeAsyncResult, err error) (state repo_model.GitHubMergeState, uuid, message string) {
	if accepted, ok := errors.AsType[*github.AcceptedError](err); ok { // go-github reports GitHub's usual 202 as an error
		result = new(github.PullRequestMergeAsyncResult)
		err = json.Unmarshal(accepted.Raw, result)
	}
	if err != nil {
		if refused, ok := errors.AsType[*github.ErrorResponse](err); ok && refused.Response != nil {
			// GitHub explains some refusals in the shape of a result, and names the request it is working on in a conflict
			answer := new(github.PullRequestMergeAsyncResult)
			_ = json.NewDecoder(refused.Response.Body).Decode(answer)
			reason := cmp.Or(answer.GetDetails().GetMessage(), refused.Message)
			switch code := refused.Response.StatusCode; {
			case code == http.StatusConflict:
				id := answer.GetDetails().GetUUID()
				return util.Iif(id == "", repo_model.GitHubMergeSending, repo_model.GitHubMergePending), id, reason
			case code >= 400 && code < 500 && reason != "":
				return repo_model.GitHubMergeFailed, "", reason
			case code >= 400 && code < 500:
				return repo_model.GitHubMergeFailed, "", classify(err).Error()
			}
		}
		if refusedOutright(err) {
			return repo_model.GitHubMergeFailed, "", classify(err).Error()
		}
		return repo_model.GitHubMergeSending, "", ""
	}
	details := result.GetDetails()
	switch result.GetStatus() {
	case "failed":
		state = repo_model.GitHubMergeFailed
	case "enqueued":
		state = repo_model.GitHubMergeEnqueued
	default: // merged stays pending until the import has the commit
		state = repo_model.GitHubMergePending
	}
	return state, details.GetUUID(), details.GetMessage()
}

// settleMerges asks what became of the merges GitHub was asked for
func (im *importer) settleMerges(ctx context.Context) error {
	merges, err := repo_model.FindWaitingGitHubMerges(ctx, im.repo.ID)
	if err != nil {
		return err
	}
	for _, merge := range merges {
		if err := im.settleMerge(ctx, merge); err != nil {
			if isFatal(err) {
				return err
			}
			im.problem("GitHub merge: %v", err)
		}
	}
	return nil
}

func (im *importer) settleMerge(ctx context.Context, merge *repo_model.GitHubMerge) error {
	pr, err := issues_model.GetPullRequestByID(ctx, merge.PullID)
	if issues_model.IsErrPullRequestNotExist(err) {
		return repo_model.DeleteGitHubMerge(ctx, merge.PullID)
	} else if err != nil {
		return err
	}
	item, err := repo_model.GetGitHubSyncItemByLocal(ctx, im.repo.ID, repo_model.GitHubItemIssue, pr.IssueID)
	if err != nil || item == nil {
		return err
	}
	number := int(item.RemoteID)
	pull, err := im.getPull(ctx, number)
	if err != nil {
		return err
	}
	if pull.GetMerged() {
		return im.applyPull(ctx, pr, pull)
	}
	if merge.PullID != merge.AskedPullID { // a layer below follows the request it belongs to
		if asked, err := repo_model.GetGitHubMerge(ctx, merge.AskedPullID); err != nil || asked != nil {
			return err
		}
		return repo_model.DeleteGitHubMerge(ctx, merge.PullID)
	}
	if pull.GetState() == "closed" {
		return repo_model.UpdateGitHubMerge(ctx, merge.AskedPullID, repo_model.GitHubMergeFailed, merge.UUID, "The pull request was closed on GitHub without merging")
	}
	// the project's token may only read, and GitHub shows the result of a merge to those who can write
	clients := []*github.Client{im.client}
	account, err := repo_model.GetUsableGitHubAccount(ctx, merge.DoerID)
	if err == nil {
		own, err := accountClient(account)
		if err != nil {
			return err
		}
		clients = []*github.Client{own, im.client}
	} else if !errors.Is(err, util.ErrPermissionDenied) {
		return err
	}
	age := int64(timeutil.TimeStampNow() - merge.CreatedUnix)
	var unanswered error
	for _, client := range clients {
		if merge.State == repo_model.GitHubMergeEnqueued { // the request ended when the queue took it, only the queue says what became of it
			queued, err := im.inMergeQueue(ctx, client, number)
			if err == nil && !queued {
				return repo_model.UpdateGitHubMerge(ctx, merge.AskedPullID, repo_model.GitHubMergeFailed, merge.UUID, "It left GitHub's merge queue without being merged")
			} else if err == nil {
				return nil
			}
			unanswered = classify(err)
		} else if merge.UUID != "" {
			result, _, err := client.PullRequests.GetMergeAsyncResult(ctx, im.s.Owner, im.s.Name, number, merge.UUID)
			if _, accepted := errors.AsType[*github.AcceptedError](err); err == nil || accepted {
				state, _, message := mergeAnswer(result, err)
				return repo_model.UpdateGitHubMerge(ctx, merge.AskedPullID, state, merge.UUID, message)
			}
			unanswered = classify(err)
		}
		if client != im.client && errors.Is(unanswered, ErrTokenRejected) {
			if err := repo_model.RejectGitHubAccount(ctx, account); err != nil {
				return err
			}
		}
	}
	if age > forgottenAfter || (merge.State == repo_model.GitHubMergeSending && age > unconfirmedAfter) {
		return repo_model.UpdateGitHubMerge(ctx, merge.AskedPullID, repo_model.GitHubMergeFailed, merge.UUID, "GitHub did not merge it and gave no reason")
	}
	if errors.Is(unanswered, ErrNotFound) {
		return nil
	}
	return unanswered
}

// inMergeQueue is only answered by GraphQL. A pull request that is no longer open counts as queued, the next import has its end.
func (im *importer) inMergeQueue(ctx context.Context, client *github.Client, number int) (bool, error) {
	req, err := client.NewRequest(ctx, http.MethodPost, "graphql", map[string]any{
		"query":     "query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){isInMergeQueue state}}}",
		"variables": map[string]any{"owner": im.s.Owner, "name": im.s.Name, "number": number},
	})
	if err != nil {
		return false, err
	}
	var answer struct {
		Data struct {
			Repository struct {
				PullRequest *struct {
					IsInMergeQueue bool   `json:"isInMergeQueue"`
					State          string `json:"state"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if _, err := client.Do(req, &answer); err != nil {
		return false, err
	}
	pull := answer.Data.Repository.PullRequest
	if pull == nil {
		return false, ErrNotFound
	}
	return pull.IsInMergeQueue || pull.State != "OPEN", nil
}

// checkNoOpenMerge keeps the connection as it is until GitHub has decided, or is known to have forgotten
func checkNoOpenMerge(ctx context.Context, repoID int64) error {
	merges, err := repo_model.FindWaitingGitHubMerges(ctx, repoID)
	if err != nil {
		return err
	}
	for _, merge := range merges {
		if int64(timeutil.TimeStampNow()-merge.CreatedUnix) < forgottenAfter {
			return errMergeOpen
		}
	}
	return nil
}
