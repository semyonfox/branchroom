// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/egress"
	"gitea.dev/modules/egress/policy"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"github.com/google/go-github/v93/github"
	lru "github.com/hashicorp/golang-lru/v2"
)

// the only hosts sync talks to, tests point them at a local fake GitHub
var (
	APIBaseURL = "https://api.github.com/"
	GitBaseURL = "https://github.com/"
)

var (
	errSkipped       = errors.New("skipped, the reason is recorded as a problem")
	ErrTokenRejected = errors.New("GitHub rejected the token")
	ErrNotFound      = errors.New("the GitHub repository was not found, or the token can not read it")
	ErrForbidden     = errors.New("the token is not allowed to do this on GitHub")
	ErrUnavailable   = errors.New("GitHub could not be reached")
	errNoToken       = util.NewInvalidArgumentErrorf("the token was deleted together with the access of the person who connected this repository, connect it again")
	errReplaced      = util.NewInvalidArgumentErrorf("another repository on GitHub has this name now, nothing is synced with it until you connect it again")
	errGone          = errors.New("it was deleted on GitHub or moved to another repository there")
)

// rateLimitError carries when GitHub accepts requests again
type rateLimitError struct{ until time.Time }

func (e *rateLimitError) Error() string {
	return "rate limited by GitHub until " + e.until.UTC().Format(time.RFC3339)
}

func (e *rateLimitError) Is(target error) bool { return target == ErrUnavailable }

func cloneURL(s *repo_model.GitHubSync) string {
	return GitBaseURL + s.Owner + "/" + s.Name + ".git"
}

func encrypt(value string) (string, error) {
	return secret.EncryptSecret(setting.SecretKey, value)
}

func decrypt(value string) (string, error) {
	return secret.DecryptSecret(setting.SecretKey, value)
}

type cachedAnswer struct {
	etag string
	link string
	body []byte
}

type cacheKey struct {
	auth [sha256.Size]byte
	url  string
}

const maxCachedBody = 64 * 1024

var answers, _ = lru.New[cacheKey, cachedAnswer](2000)

// politeTransport keeps polling cheap, GitHub does not count an answer that has not changed since its ETag.
// It also leaves a fifth of the hourly limit to the token's owner, who shares it across all their tokens.
type politeTransport struct {
	next        http.RoundTripper
	pausedUntil atomic.Int64
}

func (t *politeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if until := time.Unix(t.pausedUntil.Load(), 0); time.Now().Before(until) {
		return nil, &rateLimitError{until: until}
	}
	key := cacheKey{auth: sha256.Sum256([]byte(req.Header.Get("Authorization"))), url: req.URL.String()}
	cached, ok := answers.Get(key)
	if ok = ok && req.Method == http.MethodGet; ok {
		req = req.Clone(req.Context())
		req.Header.Set("If-None-Match", cached.etag)
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	limit, _ := strconv.Atoi(resp.Header.Get("X-RateLimit-Limit"))
	left, _ := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining"))
	if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && left < limit/5 {
		t.pausedUntil.Store(reset)
	}
	if ok && resp.StatusCode == http.StatusNotModified {
		_ = resp.Body.Close()
		resp.StatusCode, resp.Status = http.StatusOK, "200 OK"
		resp.Header.Set("Link", cached.link)
		resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(cached.body)), int64(len(cached.body))
		return resp, nil
	}
	etag := resp.Header.Get("ETag")
	if req.Method != http.MethodGet || resp.StatusCode != http.StatusOK || etag == "" {
		return resp, nil
	}
	start, err := io.ReadAll(io.LimitReader(resp.Body, maxCachedBody+1))
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	if len(start) <= maxCachedBody {
		answers.Add(key, cachedAnswer{etag: etag, link: resp.Header.Get("Link"), body: start})
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(start), resp.Body), resp.Body}
	return resp, nil
}

var repoPath = regexp.MustCompile(`/repos/[^/]+/[^/]+$`)

// checkRedirect finds a renamed repository again and follows nothing else. GitHub also redirects from an issue that was
// transferred, and a write that follows would end up in another repository, or as a read that looks like it worked.
func checkRedirect(_ *http.Request, via []*http.Request) error {
	if len(via) < 5 && via[0].Method == http.MethodGet && repoPath.MatchString(via[0].URL.Path) {
		return nil
	}
	return http.ErrUseLastResponse
}

func newClient(token string) (*github.Client, error) {
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, ErrTokenRejected // it could not even be sent
	}
	// the migration egress policy applies blocked hosts and the allow list on every connection
	transport := &politeTransport{next: egress.NewMigrationPolicy().WrapTransport(policy.DefaultHTTPTransport())}
	httpClient := &http.Client{Transport: transport, Timeout: time.Minute, CheckRedirect: checkRedirect}
	return github.NewClient(github.WithHTTPClient(httpClient), github.WithAuthToken(token), github.WithEnterpriseURLs(APIBaseURL, APIBaseURL))
}

func clientFor(s *repo_model.GitHubSync) (*github.Client, error) {
	if s.Token == "" {
		return nil, errNoToken
	}
	token, err := decrypt(s.Token)
	if err != nil {
		return nil, fmt.Errorf("clientFor: %w", err)
	}
	return newClient(token)
}

// gitAuthEnv hands the token to git through the environment, so it never reaches a remote URL, git config or a log
func gitAuthEnv(s *repo_model.GitHubSync) ([]string, error) {
	token, err := decrypt(s.Token)
	if err != nil {
		return nil, fmt.Errorf("gitAuthEnv: %w", err)
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return append(os.Environ(),
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http."+GitBaseURL+".extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	), nil
}

// classify turns GitHub's answers into errors the status page can explain, without the request URL or token
func classify(err error) error {
	if err == nil {
		return nil
	}
	if rate, ok := errors.AsType[*rateLimitError](err); ok {
		return rate
	}
	if rate, ok := errors.AsType[*github.RateLimitError](err); ok {
		return &rateLimitError{until: rate.Rate.Reset.Time}
	}
	if abuse, ok := errors.AsType[*github.AbuseRateLimitError](err); ok {
		wait := time.Minute
		if abuse.RetryAfter != nil {
			wait = *abuse.RetryAfter
		}
		return &rateLimitError{until: time.Now().Add(wait)}
	}
	if _, ok := errors.AsType[*github.RedirectionError](err); ok {
		return errGone
	}
	var resp *github.ErrorResponse
	if errors.As(err, &resp) && resp.Response != nil {
		switch resp.Response.StatusCode {
		case http.StatusUnauthorized:
			return ErrTokenRejected
		case http.StatusNotFound:
			return ErrNotFound
		case http.StatusForbidden:
			return ErrForbidden
		case http.StatusGone:
			return errGone
		case http.StatusTooManyRequests:
			wait, _ := strconv.Atoi(resp.Response.Header.Get("Retry-After"))
			return &rateLimitError{until: time.Now().Add(max(time.Minute, time.Duration(wait)*time.Second))}
		}
		messages := []string{resp.Message}
		for _, detail := range resp.Errors {
			if detail.Message != "" {
				messages = append(messages, detail.Message)
			}
		}
		if resp.Response.StatusCode >= http.StatusInternalServerError {
			return fmt.Errorf("%w: it answered %d", ErrUnavailable, resp.Response.StatusCode)
		}
		return fmt.Errorf("GitHub answered %d: %s", resp.Response.StatusCode, strings.Join(messages, ", "))
	}
	if request, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("%w: %w", ErrUnavailable, request.Err)
	}
	return err
}

func pausedUntil(err error) (timeutil.TimeStamp, bool) {
	if rate, ok := errors.AsType[*rateLimitError](err); ok {
		return timeutil.TimeStamp(rate.until.Unix()), true
	}
	return 0, false
}

// refusedOutright says that GitHub certainly did not store what it was sent
func refusedOutright(err error) bool {
	if resp, ok := errors.AsType[*github.ErrorResponse](err); ok && resp.Response != nil {
		return resp.Response.StatusCode >= 400 && resp.Response.StatusCode < 500
	}
	_, redirected := errors.AsType[*github.RedirectionError](err)
	_, paused := pausedUntil(classify(err))
	return redirected || paused
}

// openRepo starts everything that talks to a connected repository. It follows a rename on GitHub, and refuses when the
// name belongs to another repository now or when people there could see what is private here.
func openRepo(ctx context.Context, s *repo_model.GitHubSync, repo *repo_model.Repository, mode repo_model.GitHubSyncMode) (*github.Client, *github.Repository, error) {
	client, err := clientFor(s)
	if err != nil {
		return nil, nil, err
	}
	gh, err := remoteRepo(ctx, client, s)
	if err != nil {
		return nil, nil, err
	}
	if s.RemoteID != 0 && s.RemoteID != gh.GetID() {
		return nil, nil, errReplaced
	}
	if s.RemoteID == 0 || s.FullName() != gh.GetFullName() {
		if s.Owner, s.Name, err = parseName(gh.GetFullName()); err != nil {
			return nil, nil, err
		}
		s.RemoteID = gh.GetID()
		if err := repo_model.UpdateGitHubSyncCols(ctx, s, "owner", "name", "remote_id"); err != nil {
			return nil, nil, err
		}
	}
	return client, gh, checkAllowed(ctx, mode, repo, gh)
}

// remoteRepo is what sync needs to know about the GitHub repository before it writes there
func remoteRepo(ctx context.Context, client *github.Client, s *repo_model.GitHubSync) (*github.Repository, error) {
	repo, _, err := client.Repositories.Get(ctx, s.Owner, s.Name)
	return repo, classify(err)
}
