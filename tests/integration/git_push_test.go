// Copyright 2024 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/secretscan"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"
	secret_service "gitea.dev/services/secrets"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitPushSecretCoverage(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		defer test.MockVariableValue(&setting.SecretScanning.PushProtection, true)()
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo, err := repo_service.CreateRepository(t.Context(), owner, owner, repo_service.CreateRepoOptions{
			Name: "secret-coverage", DefaultBranch: "master",
		})
		require.NoError(t, err)
		gitPath := t.TempDir()
		doGitInitTestRepository(gitPath)(t)
		remote := *u
		remote.Path = repo.FullName() + ".git"
		remote.User = url.UserPassword(owner.LowerName, userPassword)
		doGitAddRemote(gitPath, "origin", &remote)(t)
		doGitPushTestRepository(gitPath, "origin", "master")(t)

		match := "AKIA" + "Q3EGRKMT2OQ5VY7Z"
		writeCommit := func(t *testing.T, branch, path, text string) {
			t.Helper()
			doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
				LocalRepoPath: gitPath, CheckoutBranch: branch, TreeFilePath: path, TreeFileContent: text,
			})(t)
		}
		newBranch := func(t *testing.T, name string) {
			t.Helper()
			doGitCheckoutBranch(gitPath, "master")(t)
			doGitCreateBranch(gitPath, name)(t)
		}
		assertRejected := func(t *testing.T, reason string, refspecs ...string) {
			t.Helper()
			_, stderr, err := gitcmd.NewCommand("push", "origin").AddDynamicArguments(refspecs...).WithDir(gitPath).RunStdString(t.Context())
			require.Error(t, err, "push should be rejected")
			assert.Contains(t, stderr, reason)
		}

		t.Run("Tag", func(t *testing.T) {
			newBranch(t, "tag-source")
			writeCommit(t, "tag-source", "app.env", match+"\n")
			for _, name := range []string{"lightweight", "annotated"} {
				t.Run(name, func(t *testing.T) {
					cmd := gitcmd.NewCommand("tag")
					if name == "annotated" {
						cmd.AddArguments("-m", "annotated test tag")
					}
					require.NoError(t, cmd.AddDynamicArguments(name).WithDir(gitPath).RunWithStderr(t.Context()))
					ref := git.TagPrefix + name
					assertRejected(t, "AWS access key in app.env", ref)
					assert.False(t, git.IsReferenceExist(t.Context(), repo, ref))
				})
			}
			require.NoError(t, gitcmd.NewCommand("tag", "clean-tag", "master").WithDir(gitPath).RunWithStderr(t.Context()))
			doGitPushTestRepository(gitPath, "origin", "refs/tags/clean-tag")(t)
		})

		t.Run("AGit", func(t *testing.T) {
			newBranch(t, "agit-source")
			writeCommit(t, "agit-source", "app.env", match+"\n")
			_, stderr, err := gitcmd.NewCommand("push", "origin", "-o", "title=Secret scan fixture", "HEAD:refs/for/master/scan-fixture").
				WithDir(gitPath).RunStdString(t.Context())
			require.Error(t, err, "AGit push should be rejected")
			assert.Contains(t, stderr, "AWS access key in app.env")
			assert.False(t, git.IsReferenceExist(t.Context(), repo, "refs/pull/1/head"))
		})

		t.Run("Attributes", func(t *testing.T) {
			writeCommit(t, "master", ".gitattributes", "*.scan-env -diff\n") // git 2.43 introduced loading attributes from HEAD in bare repos
			doGitPushTestRepository(gitPath, "origin", "master")(t)
			newBranch(t, "attributes")
			writeCommit(t, "attributes", "app.scan-env", match+"\n")
			assertRejected(t, "AWS access key in app.scan-env", "attributes")
		})

		t.Run("CleanMergeOfExistingContent", func(t *testing.T) {
			newBranch(t, "old-content")
			writeCommit(t, "old-content", "old.env", match+"\n")
			func() {
				defer test.MockVariableValue(&setting.SecretScanning.PushProtection, false)()
				doGitPushTestRepository(gitPath, "origin", "old-content")(t)
			}()
			newBranch(t, "merge-existing")
			writeCommit(t, "merge-existing", "other", "other change\n")
			require.NoError(t, gitcmd.NewCommand("merge", "--no-ff", "--no-edit", "old-content").
				WithEnv([]string{"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com"}).
				WithDir(gitPath).RunWithStderr(t.Context()))
			doGitPushTestRepository(gitPath, "origin", "merge-existing")(t)
		})

		t.Run("ExistingAuxiliaryRef", func(t *testing.T) {
			const ref = "refs/notes/scan-fixture"
			newBranch(t, "notes-source")
			writeCommit(t, "notes-source", "old-note.txt", match+"\n")
			func() {
				defer test.MockVariableValue(&setting.SecretScanning.PushProtection, false)()
				doGitPushTestRepository(gitPath, "origin", "HEAD:"+ref)(t)
			}()
			writeCommit(t, "notes-source", "new-note.txt", "a clean note\n")
			doGitPushTestRepository(gitPath, "origin", "HEAD:"+ref)(t)
		})

		t.Run("SizeLimit", func(t *testing.T) {
			defer test.MockVariableValue(&secret_service.PushScanTestLimits.Bytes, new(int64(300)))()
			defer test.MockVariableValue(&setting.SecretScanning.AllowBypass, true)()
			newBranch(t, "scan-budget")
			writeCommit(t, "scan-budget", "large.txt", strings.Repeat("ordinary fixture text\n", 24))
			assertRejected(t, "secret scan exceeded its size limit", "scan-budget", "master:refs/heads/budget-peer")
			assert.False(t, git.IsReferenceExist(t.Context(), repo, "refs/heads/scan-budget"))
			assert.False(t, git.IsReferenceExist(t.Context(), repo, "refs/heads/budget-peer"))
			doGitPushTestRepository(gitPath, "origin", "scan-budget", "-o", "secret_scanning.allow=generated text")(t)
			notices, err := system_model.Notices(t.Context(), 1, 50)
			require.NoError(t, err)
			assert.True(t, slices.ContainsFunc(notices, func(notice *system_model.Notice) bool {
				return strings.Contains(notice.Description, "branch scan-budget") &&
					strings.Contains(notice.Description, "secret scan exceeded its size limit")
			}))

			defer test.MockVariableValue(&setting.SecretScanning.AllowBypass, false)()
			require.NoError(t, gitcmd.NewCommand("rm", "large.txt").WithDir(gitPath).RunWithStderr(t.Context()))
			signature := git.Signature{Name: "Test", Email: "test@example.com"}
			require.NoError(t, gitCommitChangesDeprecated(t.Context(), gitPath, gitCommitChangesOptions{
				Author: &signature, Committer: &signature, Message: "Delete generated file",
			}))
			doGitPushTestRepository(gitPath, "origin", "scan-budget")(t)
		})

		t.Run("Deadline", func(t *testing.T) {
			defer test.MockVariableValue(&secret_service.PushScanTestLimits.Timeout, new(time.Duration(0)))()
			defer test.MockVariableValue(&setting.SecretScanning.AllowBypass, false)()
			newBranch(t, "scan-deadline")
			writeCommit(t, "scan-deadline", "normal.txt", "a small clean change\n")
			assertRejected(t, "secret scan ran out of time", "scan-deadline")
			assert.False(t, git.IsReferenceExist(t.Context(), repo, "refs/heads/scan-deadline"))
		})

		t.Run("BypassNotice", func(t *testing.T) {
			defer test.MockVariableValue(&setting.SecretScanning.AllowBypass, true)()
			newBranch(t, "notice-fixture")
			writeCommit(t, "notice-fixture", "app.env", strings.Repeat(match+"\n", 6))
			const noticeLimit = "Only the first five matches are shown. There may be more."
			assertRejected(t, noticeLimit, "notice-fixture")

			t.Run("SaveFails", func(t *testing.T) {
				failSecretBypassNoticeWrites(t)
				_, stderr, err := gitcmd.NewCommand("push", "-o", "secret_scanning.allow=a test key", "origin", "notice-fixture").
					WithDir(gitPath).RunStdString(t.Context())
				require.Error(t, err)
				assert.Contains(t, stderr, "Internal Server Error")
				assert.False(t, git.IsReferenceExist(t.Context(), repo, "refs/heads/notice-fixture"))
			})

			doGitPushTestRepository(gitPath, "origin", "notice-fixture", "-o", "secret_scanning.allow=a test key")(t)
			notices, err := system_model.Notices(t.Context(), 1, 50)
			require.NoError(t, err)
			assert.True(t, slices.ContainsFunc(notices, func(notice *system_model.Notice) bool {
				return strings.Contains(notice.Description, "branch notice-fixture") &&
					strings.Contains(notice.Description, noticeLimit)
			}))
		})
	})
}

func failSecretBypassNoticeWrites(t *testing.T) {
	t.Helper()
	if !setting.Database.Type.IsSQLite3() {
		t.Skip("the notice write failure fixture uses a SQLite trigger")
	}
	_, err := db.GetEngine(t.Context()).Exec(`CREATE TRIGGER reject_secret_bypass_notice
		BEFORE INSERT ON notice WHEN NEW.description LIKE '%bypassed secret push protection on%'
		BEGIN SELECT RAISE(ABORT, 'fixture rejected secret bypass notice'); END`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.GetEngine(context.WithoutCancel(t.Context())).Exec("DROP TRIGGER reject_secret_bypass_notice")
		require.NoError(t, err)
	})
}

func TestGitPush(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		t.Run("Branches", func(t *testing.T) {
			defer tests.PrintCurrentTest(t)()
			testGitPush(t, u)
		})

		t.Run("PullRequestOptions", func(t *testing.T) {
			defer test.MockVariableValue(&setting.Repository.PullRequest.DefaultDeleteBranchAfterMerge, false)()
			owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			repo, err := repo_service.CreateRepository(t.Context(), owner, owner, repo_service.CreateRepoOptions{
				Name: "push-pull-request", AutoInit: true, DefaultBranch: "master", Readme: "Default",
			})
			require.NoError(t, err)
			protection := &git_model.ProtectedBranch{
				RepoID: repo.ID, RuleName: "master",
				ProtectedBranchConfig: git_model.ProtectedBranchConfig{RequiredApprovals: 1, IgnoreStaleApprovals: true},
			}
			require.NoError(t, git_model.UpdateProtectBranch(t.Context(), repo, protection, git_model.WhitelistOptions{}))
			for _, name := range []string{"feature", "from push", "updated"} {
				require.NoError(t, issues_model.NewLabel(t.Context(), &issues_model.Label{RepoID: repo.ID, Name: name, Color: "0052cc"}))
			}

			remote := *u
			remote.Path = repo.FullName() + ".git"
			remote.User = url.UserPassword(owner.LowerName, userPassword)
			gitPath := t.TempDir()
			doGitClone(gitPath, &remote)(t)
			const head = "push-options"
			const auto = "merge_request.merge_when_pipeline_succeeds"
			doGitCreateBranch(gitPath, head)(t)
			_, err = generateCommitWithNewData(t.Context(), testFileSizeSmall, gitPath, "user2@example.com", "User Two", "create-")
			require.NoError(t, err)
			_, stderr, err := gitcmd.NewCommand("push", "origin", head,
				"-o", "merge_request.create", "-o", "merge_request.title=Open from Git",
				"-o", "merge_request.label=feature", "-o", "merge_request.label=from push", "-o", "merge_request.label=missing",
				"-o", auto, "-o", "merge_request.remove_source_branch").WithDir(gitPath).RunStdString(t.Context())
			require.NoError(t, err, "%s", stderr)
			t.Log(stderr)
			pr, err := issues_model.GetUnmergedPullRequest(t.Context(), repo.ID, repo.ID, head, "master", issues_model.PullRequestFlowGithub)
			require.NoError(t, err)
			prURL := fmt.Sprintf("%s/pulls/%d", repo.HTMLURL(), pr.Index)
			assert.Contains(t, stderr, prURL)
			assert.Contains(t, stderr, `unknown label "missing"`)
			assert.Contains(t, stderr, "auto-merge scheduled")
			require.NoError(t, pr.LoadIssue(t.Context()))
			assert.Equal(t, "Open from Git", pr.Issue.Title)
			scheduled := unittest.AssertExistsAndLoadBean(t, &pull_model.AutoMerge{PullID: pr.ID})
			assert.True(t, scheduled.DeleteBranchAfterMerge)

			require.NoError(t, queue.GetManager().FlushAll(t.Context(), 5*time.Second))
			reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
			headSHA, err := git.GetFullCommitID(t.Context(), repo, git.BranchPrefix+head)
			require.NoError(t, err)
			review, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
				Issue: pr.Issue, Reviewer: reviewer, Type: issues_model.ReviewTypeApprove, CommitID: headSHA, Official: true,
			})
			require.NoError(t, err)
			require.True(t, issues_model.HasEnoughApprovals(t.Context(), protection, pr, headSHA))

			_, err = generateCommitWithNewData(t.Context(), testFileSizeSmall, gitPath, "user2@example.com", "User Two", "update-")
			require.NoError(t, err)
			withKeyFile(t, "push-options-key", func(keyFile string) {
				keyCtx := NewAPITestContext(t, owner.Name, repo.Name, auth_model.AccessTokenScopeWriteUser)
				doAPICreateUserKey(keyCtx, "push-options-key", keyFile)(t)
				doGitAddRemote(gitPath, "ssh", createSSHUrl(keyCtx.GitPath(), u))(t)
				_, stderr, err := gitcmd.NewCommand("push", "ssh", head,
					"-o", "merge_request.create", "-o", "merge_request.target=master", "-o", "merge_request.description=Updated from Git",
					"-o", "merge_request.label=updated", "-o", auto).WithDir(gitPath).RunStdString(t.Context())
				require.NoError(t, err, "%s", stderr)
				t.Log(stderr)
				assert.Contains(t, stderr, prURL)
				assert.Contains(t, stderr, "auto-merge already scheduled")
			})
			updated := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: head})
			assert.Equal(t, pr.ID, updated.ID)
			assert.Equal(t, 1, unittest.GetCount(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: head}))
			require.NoError(t, updated.LoadIssue(t.Context()))
			assert.Equal(t, "Updated from Git", updated.Issue.Content)
			require.NoError(t, updated.Issue.LoadLabels(t.Context()))
			var names []string
			for _, label := range updated.Issue.Labels {
				names = append(names, label.Name)
			}
			assert.ElementsMatch(t, []string{"feature", "from push", "updated"}, names)
			assert.Equal(t, scheduled.ID, unittest.AssertExistsAndLoadBean(t, &pull_model.AutoMerge{PullID: updated.ID}).ID)
			assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: review.ID}).Stale)
			require.NoError(t, queue.GetManager().FlushAll(t.Context(), 5*time.Second))
			assert.False(t, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}).HasMerged)

			const stacked = "stacked"
			doGitCreateBranch(gitPath, stacked)(t)
			doGitPushTestRepository(gitPath, "origin", stacked)(t)
			_, err = generateCommitWithNewData(t.Context(), testFileSizeSmall, gitPath, "user2@example.com", "User Two", "stacked-")
			require.NoError(t, err)
			doGitPushTestRepository(gitPath, "origin", stacked, "-o", "merge_request.create", "-o", "merge_request.target="+head)(t)
			stackedPR, err := issues_model.GetUnmergedPullRequest(t.Context(), repo.ID, repo.ID, stacked, head, issues_model.PullRequestFlowGithub)
			require.NoError(t, err)

			token := &auth_model.AccessToken{UID: owner.ID, Name: "push-options-repository", Scope: auth_model.AccessTokenScopeWriteRepository}
			require.NoError(t, auth_model.NewAccessToken(t.Context(), token))
			tokenRemote := remote
			tokenRemote.User = url.UserPassword(owner.LowerName, token.Token)
			doGitAddRemote(gitPath, "scoped", &tokenRemote)(t)
			_, err = generateCommitWithNewData(t.Context(), testFileSizeSmall, gitPath, "user2@example.com", "User Two", "stacked-update-")
			require.NoError(t, err)
			_, stderr, err = gitcmd.NewCommand("push", "scoped", stacked,
				"-o", "merge_request.create", "-o", "merge_request.description=Still stacked",
				"-o", "merge_request.label=feature").WithDir(gitPath).RunStdString(t.Context())
			require.NoError(t, err)
			assert.Contains(t, stderr, "requires a token with write:issue scope")
			assert.Equal(t, 1, unittest.GetCount(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: stacked}))
			require.NoError(t, stackedPR.LoadIssue(t.Context()))
			assert.Equal(t, "Still stacked", stackedPR.Issue.Content)
			require.NoError(t, stackedPR.Issue.LoadLabels(t.Context()))
			assert.Empty(t, stackedPR.Issue.Labels)

			stackedSHA, err := git.GetFullCommitID(t.Context(), repo, git.BranchPrefix+stacked)
			require.NoError(t, err)
			ctx := t.Context()
			require.EventuallyWithT(t, func(t *assert.CollectT) {
				comments, err := issues_model.FindComments(ctx, &issues_model.FindCommentsOptions{
					IssueID: stackedPR.IssueID, Type: issues_model.CommentTypePullRequestPush,
				})
				require.NoError(t, err)
				require.Len(t, comments, 2)
				push, err := comments[1].GetPushActionContent()
				require.NoError(t, err)
				assert.Equal(t, []string{stackedSHA}, push.CommitIDs)
			}, 5*time.Second, 10*time.Millisecond)

			fork, err := repo_service.ForkRepository(t.Context(), reviewer, reviewer, repo_service.ForkRepoOptions{
				BaseRepo: repo, Name: "push-pull-request-fork",
			})
			require.NoError(t, err)
			forkRemote := *u
			forkRemote.Path = fork.FullName() + ".git"
			forkRemote.User = url.UserPassword(reviewer.LowerName, userPassword)
			doGitAddRemote(gitPath, "fork", &forkRemote)(t)
			const forkBranch = "fork-topic"
			const forkTag = "fork-options-tag"
			require.NoError(t, gitcmd.NewCommand("tag", forkTag).WithDir(gitPath).RunWithStderr(t.Context()))
			_, stderr, err = gitcmd.NewCommand("push", "fork", stacked+":"+forkBranch, forkTag, "-o", "merge_request.create").WithDir(gitPath).RunStdString(t.Context())
			require.NoError(t, err, "%s", stderr)
			assert.Contains(t, stderr, "base repository's compare page")
			assert.Contains(t, stderr, fork.HTMLURL()+"/pulls/new/"+forkBranch)
			resp := MakeRequest(t, NewRequest(t, "GET", fork.Link()+"/pulls/new/"+forkBranch), http.StatusSeeOther)
			assert.Contains(t, resp.Header().Get("Location"), repo.Link()+"/compare/master...")
			unittest.AssertNotExistsBean(t, &issues_model.PullRequest{HeadRepoID: fork.ID, HeadBranch: forkBranch})
			unittest.AssertExistsAndLoadBean(t, &repo_model.Release{RepoID: fork.ID, TagName: forkTag})

			var refspecs []string
			for i := range 11 {
				refspecs = append(refspecs, fmt.Sprintf("HEAD:refs/heads/many-%d", i))
			}
			_, stderr, err = gitcmd.NewCommand("push", "origin", "-o", "merge_request.create").AddDynamicArguments(refspecs...).WithDir(gitPath).RunStdString(t.Context())
			require.NoError(t, err, "%s", stderr)
			assert.Contains(t, stderr, "at most 10 branches per push")
			unittest.AssertNotExistsBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "many-0"})
		})

		t.Run("VisibilityOption", func(t *testing.T) {
			defer tests.PrintCurrentTest(t)()
			user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			repo, err := repo_service.CreateRepository(t.Context(), user, user, repo_service.CreateRepoOptions{
				Name:          "repo-visibility-option",
				AutoInit:      false,
				DefaultBranch: "master",
				IsPrivate:     false,
			})
			require.NoError(t, err)
			require.NotEmpty(t, repo)

			gitPath := t.TempDir()
			doGitInitTestRepository(gitPath)(t)

			oldPath, oldUser := u.Path, u.User
			defer func() { u.Path, u.User = oldPath, oldUser }()
			u.Path = repo.FullName() + ".git"
			u.User = url.UserPassword(user.LowerName, userPassword)
			doGitAddRemote(gitPath, "origin", u)(t)

			// The first push into an empty repository is a "push-to-create", so the
			// repo.private push option is honored to set the initial visibility.
			doGitPushTestRepository(gitPath, "origin", "master", "-o", "repo.private=true")(t)
			repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID})
			assert.True(t, repo.IsPrivate, "repo.private option should apply on push-to-create")

			// The repository is now populated; a later push must NOT silently flip
			// visibility, otherwise a repo admin could change it bypassing the audit
			// trail, webhooks, and notifications a proper settings change would fire.
			doGitCreateBranch(gitPath, "branch2")(t)
			doGitPushTestRepository(gitPath, "origin", "branch2", "-o", "repo.private=false")(t)
			repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID})
			assert.True(t, repo.IsPrivate, "repo.private option must be ignored on an existing repository")

			defer test.MockVariableValue(&setting.Repository.ForcePrivate, true)()
			forcedRepo, err := repo_service.CreateRepository(t.Context(), user, user, repo_service.CreateRepoOptions{Name: "repo-visibility-forced", DefaultBranch: "master", IsPrivate: true})
			require.NoError(t, err)
			u.Path = forcedRepo.FullName() + ".git"
			doGitAddRemote(gitPath, "forced", u)(t)
			doGitPushTestRepository(gitPath, "forced", "master", "-o", "repo.private=false")(t)
			assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: forcedRepo.ID}).IsPrivate)

			defer test.MockVariableValue(&setting.Repository.PrivateOnly, true)()
			admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
			internal, err := repo_service.CreateRepository(t.Context(), admin, admin, repo_service.CreateRepoOptions{Name: "private-first-push"})
			require.NoError(t, err)
			u.Path = internal.FullName() + ".git"
			u.User = url.UserPassword(admin.LowerName, userPassword)
			doGitAddRemote(gitPath, "internal", u)(t)
			doGitPushTestRepository(gitPath, "internal", "master", "-o", "repo.private=false")(t)
			assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: internal.ID}).IsPrivate)
		})

		t.Run("SecretPushProtection", func(t *testing.T) {
			defer tests.PrintCurrentTest(t)()
			defer test.MockVariableValue(&setting.SecretScanning.PushProtection, true)()
			scanner, err := secretscan.NewScanner(map[string]string{"internal token": `company_[A-Za-z0-9]{32}`})
			require.NoError(t, err)
			defer test.MockVariableValue(&setting.SecretScanningScanner, scanner)()
			user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			repo, err := repo_service.CreateRepository(t.Context(), user, user, repo_service.CreateRepoOptions{Name: "repo-secret-push", DefaultBranch: "master"})
			require.NoError(t, err)
			token := &auth_model.AccessToken{UID: user.ID, Name: "live-secret", Scope: auth_model.AccessTokenScopeAll, AgentIdentity: &api.AgentIdentity{Agent: "Opus 5.5", TaskURL: "https://example.org/tasks/1"}}
			require.NoError(t, auth_model.NewAccessToken(t.Context(), token))

			gitPath := t.TempDir()
			doGitInitTestRepository(gitPath)(t)
			oldPath, oldUser := u.Path, u.User
			defer func() { u.Path, u.User = oldPath, oldUser }()
			u.Path = repo.FullName() + ".git"
			u.User = url.UserPassword(user.LowerName, token.Token)
			doGitAddRemote(gitPath, "origin", u)(t)
			doGitPushTestRepository(gitPath, "origin", "master")(t)
			u.User = url.UserPassword(user.LowerName, userPassword)
			doGitAddRemote(gitPath, "person", u)(t)

			for _, tc := range []struct {
				branch, secret, kind, redacted string
			}{
				{"leak-token", token.Token, "Cearta access token", token.Token[:8] + "********"},
				{"leak-custom", "company_" + strings.Repeat("a1B2", 8), "internal token", "company_********"},
			} {
				t.Run(tc.branch, func(t *testing.T) {
					doGitCheckoutBranch(gitPath, "master")(t)
					doGitCreateBranch(gitPath, tc.branch)(t)
					doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
						LocalRepoPath: gitPath, CheckoutBranch: tc.branch, TreeFilePath: ".env",
						TreeFileContent: "TOKEN=" + tc.secret + "\n",
					})(t)
					doGitPushTestRepositoryFail(gitPath, "origin", tc.branch)(t)
					unittest.AssertNotExistsBean(t, &git_model.Branch{RepoID: repo.ID, Name: tc.branch})
					unittest.AssertNotExistsBean(t, &branchroom_model.PushReceipt{RepoID: repo.ID, Ref: "refs/heads/" + tc.branch})

					// with the bypass turned off the option is refused
					resetBypass := test.MockVariableValue(&setting.SecretScanning.AllowBypass, false)
					t.Cleanup(resetBypass)
					doGitPushTestRepositoryFail(gitPath, "origin", tc.branch, "-o", "secret_scanning.allow=a test key")(t)
					unittest.AssertNotExistsBean(t, &git_model.Branch{RepoID: repo.ID, Name: tc.branch})
					resetBypass()

					// an agent can't let its own match through, and a person has to say why
					for _, refused := range []struct{ remote, option, message string }{
						{"origin", "secret_scanning.allow=a test key", "ask a person"},
						{"person", "secret_scanning.allow=true", "say why"},
						{"person", "secret_scanning.allow", "say why"},
					} {
						_, stderr, err := gitcmd.NewCommand("push", "-o").AddDynamicArguments(refused.option, refused.remote, tc.branch).WithDir(gitPath).RunStdString(t.Context())
						require.Error(t, err)
						assert.Contains(t, stderr, tc.kind+" in .env:1, commit")
						assert.Contains(t, stderr, refused.message)
						unittest.AssertNotExistsBean(t, &git_model.Branch{RepoID: repo.ID, Name: tc.branch})
					}
					doGitPushTestRepository(gitPath, "person", tc.branch, "-o", "secret_scanning.allow=a test key")(t)
					unittest.AssertExistsAndLoadBean(t, &git_model.Branch{RepoID: repo.ID, Name: tc.branch})
					notices, err := system_model.Notices(t.Context(), 1, 50)
					require.NoError(t, err)
					assert.True(t, slices.ContainsFunc(notices, func(n *system_model.Notice) bool {
						if !strings.Contains(n.Description, "user2 bypassed secret push protection on user2/repo-secret-push, branch "+tc.branch) {
							return false
						}
						assert.Contains(t, n.Description, tc.kind+" in .env:1 ("+tc.redacted+")")
						assert.Contains(t, n.Description, "Reason given: a test key")
						assert.NotContains(t, n.Description, tc.secret[8:])
						return true
					}), "the bypass leaves an admin notice")

					// a match a person let through doesn't stop the agent afterwards
					doGitPushTestRepository(gitPath, "origin", tc.branch+":refs/heads/agent/"+tc.branch)(t)
					receipt := unittest.AssertExistsAndLoadBean(t, &branchroom_model.PushReceipt{RepoID: repo.ID, Ref: "refs/heads/agent/" + tc.branch, TokenID: token.ID})
					assert.Equal(t, "Opus 5.5", receipt.Agent)
					sha, _, err := gitcmd.NewCommand("rev-parse").AddDynamicArguments(tc.branch).WithDir(gitPath).RunStdString(t.Context())
					require.NoError(t, err)
					assert.Equal(t, strings.TrimSpace(sha), receipt.NewSHA)
					assert.Equal(t, strings.Repeat("0", 40), receipt.OldSHA)
					assert.Equal(t, token.AgentIdentity.TaskURL, receipt.TaskURL)
				})
			}
		})

		t.Run("PullRefs", func(t *testing.T) {
			baseAPITestContext := NewAPITestContext(t, "user2", "repo1", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)

			u.Path = baseAPITestContext.GitPath()
			u.User = url.UserPassword("user2", userPassword)

			dstPath := t.TempDir()
			doGitClone(dstPath, u)(t)

			cmd := gitcmd.NewCommand("push", "--delete", "origin", "refs/pull/2/head")
			stdout, stderr, err := cmd.WithDir(dstPath).RunStdString(t.Context())
			assert.Error(t, err)
			assert.Empty(t, stdout)
			assert.NotContains(t, stderr, "[deleted]", "stderr: %s", stderr)
		})
	})
}

func testGitPush(t *testing.T, u *url.URL) {
	t.Run("Push branches at once", func(t *testing.T) {
		runTestGitPush(t, u, func(t *testing.T, gitPath string) (pushed, deleted []string) {
			for i := range 4 {
				branchName := fmt.Sprintf("branch-%d", i)
				pushed = append(pushed, branchName)
				doGitCreateBranch(gitPath, branchName)(t)
			}
			pushed = append(pushed, "master")
			_, stderr, err := gitcmd.NewCommand("push", "origin", "--all").WithDir(gitPath).RunStdString(t.Context())
			require.NoError(t, err)
			assert.NotContains(t, stderr, "Create a new pull request")

			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, LowerName: "repo-to-push"})
			assert.False(t, repo.IsEmpty)
			assert.Equal(t, "master", repo.DefaultBranch)
			return pushed, deleted
		})
	})

	t.Run("Push branches exists", func(t *testing.T) {
		runTestGitPush(t, u, func(t *testing.T, gitPath string) (pushed, deleted []string) {
			for i := range 4 {
				branchName := fmt.Sprintf("branch-%d", i)
				if i < 2 {
					pushed = append(pushed, branchName)
				}
				doGitCreateBranch(gitPath, branchName)(t)
			}
			pushed = append(pushed, "master")
			args := append([]string{"origin"}, pushed...)
			doGitPushTestRepository(gitPath, args...)(t)

			pushed = pushed[:0]
			for i := range 2 {
				branchName := fmt.Sprintf("branch-%d", i)
				pushed = append(pushed, branchName)
				doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
					LocalRepoPath:   gitPath,
					CheckoutBranch:  branchName,
					TreeFilePath:    fmt.Sprintf("file-%s.txt", branchName),
					TreeFileContent: "file " + branchName,
				})(t)
			}

			for i := 2; i < 4; i++ {
				pushed = append(pushed, fmt.Sprintf("branch-%d", i))
			}
			pushed = append(pushed, "master")

			// push all, so that master is not changed
			_, stderr, err := gitcmd.NewCommand("push", "origin", "--all").WithDir(gitPath).RunStdString(t.Context())
			require.NoError(t, err)
			assert.Contains(t, stderr, "Create a new pull request for 'branch-2'")

			return pushed, deleted
		})
	})

	t.Run("Push branches one by one", func(t *testing.T) {
		runTestGitPush(t, u, func(t *testing.T, gitPath string) (pushed, deleted []string) {
			for i := range 4 {
				branchName := fmt.Sprintf("branch-%d", i)
				doGitCreateBranch(gitPath, branchName)(t)
				doGitPushTestRepository(gitPath, "origin", branchName)(t)
				pushed = append(pushed, branchName)
			}
			return pushed, deleted
		})
	})

	t.Run("Push branch with options", func(t *testing.T) {
		runTestGitPush(t, u, func(t *testing.T, gitPath string) (pushed, deleted []string) {
			branchName := "branch-with-options"
			doGitCreateBranch(gitPath, branchName)(t)
			doGitPushTestRepository(gitPath, "origin", branchName, "-o", "repo.private=true", "-o", "repo.template=true")(t)
			pushed = append(pushed, branchName)

			return pushed, deleted
		})
	})

	t.Run("Delete branches", func(t *testing.T) {
		runTestGitPush(t, u, func(t *testing.T, gitPath string) (pushed, deleted []string) {
			doGitPushTestRepository(gitPath, "origin", "master")(t) // make sure master is the default branch instead of a branch we are going to delete
			pushed = append(pushed, "master")

			for i := range 4 {
				branchName := fmt.Sprintf("branch-%d", i)
				pushed = append(pushed, branchName)
				doGitCreateBranch(gitPath, branchName)(t)
			}
			doGitPushTestRepository(gitPath, "origin", "--all")(t)

			for i := range 2 {
				branchName := fmt.Sprintf("branch-%d", i)
				doGitPushTestRepository(gitPath, "origin", "--delete", branchName)(t)
				deleted = append(deleted, branchName)
			}
			return pushed, deleted
		})
	})

	t.Run("Push to deleted branch", func(t *testing.T) {
		runTestGitPush(t, u, func(t *testing.T, gitPath string) (pushed, deleted []string) {
			doGitPushTestRepository(gitPath, "origin", "master")(t) // make sure master is the default branch instead of a branch we are going to delete
			pushed = append(pushed, "master")

			doGitCreateBranch(gitPath, "branch-1")(t)
			doGitPushTestRepository(gitPath, "origin", "branch-1")(t)
			pushed = append(pushed, "branch-1")

			// delete and restore
			doGitPushTestRepository(gitPath, "origin", "--delete", "branch-1")(t)
			doGitPushTestRepository(gitPath, "origin", "branch-1")(t)

			return pushed, deleted
		})
	})
}

func runTestGitPush(t *testing.T, u *url.URL, gitOperation func(t *testing.T, gitPath string) (pushed, deleted []string)) {
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo, err := repo_service.CreateRepository(t.Context(), user, user, repo_service.CreateRepoOptions{
		Name:          "repo-to-push",
		Description:   "test git push",
		AutoInit:      false,
		DefaultBranch: "main",
		IsPrivate:     false,
	})
	require.NoError(t, err)
	require.NotEmpty(t, repo)

	gitPath := t.TempDir()

	doGitInitTestRepository(gitPath)(t)

	oldPath := u.Path
	oldUser := u.User
	defer func() {
		u.Path = oldPath
		u.User = oldUser
	}()
	u.Path = repo.FullName() + ".git"
	u.User = url.UserPassword(user.LowerName, userPassword)

	doGitAddRemote(gitPath, "origin", u)(t)

	gitRepo, err := git.OpenRepositoryLocal(t.Context(), gitPath)
	require.NoError(t, err)
	defer gitRepo.Close()

	pushedBranches, deletedBranches := gitOperation(t, gitPath)

	dbBranches := make([]*git_model.Branch, 0)
	require.NoError(t, db.GetEngine(t.Context()).Where("repo_id=?", repo.ID).Find(&dbBranches))
	assert.Lenf(t, dbBranches, len(pushedBranches), "mismatched number of branches in db")
	dbBranchesMap := make(map[string]*git_model.Branch, len(dbBranches))
	for _, branch := range dbBranches {
		dbBranchesMap[branch.Name] = branch
	}

	deletedBranchesMap := make(map[string]bool, len(deletedBranches))
	for _, branchName := range deletedBranches {
		deletedBranchesMap[branchName] = true
	}

	for _, branchName := range pushedBranches {
		branch, ok := dbBranchesMap[branchName]
		deleted := deletedBranchesMap[branchName]
		assert.True(t, ok, "branch %s not found in database", branchName)
		assert.Equal(t, deleted, branch.IsDeleted, "IsDeleted of %s is %v, but it's expected to be %v", branchName, branch.IsDeleted, deleted)
		commitID, err := gitRepo.GetBranchCommitID(t.Context(), branchName)
		require.NoError(t, err)
		assert.Equal(t, commitID, branch.CommitID)
	}

	require.NoError(t, repo_service.DeleteRepositoryDirectly(t.Context(), repo.ID))
}
