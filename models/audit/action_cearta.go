// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package audit

var (
	UserSignIn             = define("user:signin", "User {scope} signed in.")
	UserSignInRemembered   = define("user:signin:remembered", "User {scope} was signed in again by a remembered sign-in.")
	UserSignInFailPassword = define("user:authentication:fail:password", "Failed password sign-in for user {scope}. Repeats within a minute are left out.")
	UserOffboard           = define("user:offboard", "Ended all access of user {scope}. Kinds of access that could not be ended: {failed}.")

	UserGitBlocked = define("user:git_blocked", "Changed whether Git access to the repositories of user {scope} is blocked to {blocked}.")

	UserSuccessorName     = define("user:successor:name", "User {scope} named {successor} as successor. Private repositories included: {include_private}.")
	UserSuccessorPrivate  = define("user:successor:private", "User {scope} changed whether the successor also gets private repositories to {include_private}.")
	UserSuccessorAccept   = define("user:successor:accept", "Accepted for {successor} to be the successor of user {scope}.")
	UserSuccessorRemove   = define("user:successor:remove", "{successor} is no longer the successor of user {scope}.")
	UserSuccessorClaim    = define("user:successor:claim", "Claimed the repositories of user {scope} for {successor}.")
	UserSuccessorNotice   = define("user:successor:notice", "Sent notice {number} about the open claim to {addresses} addresses of user {scope}.")
	UserSuccessorObject   = define("user:successor:object", "User {scope} objected to the claim of {successor}, through {via}.")
	UserSuccessorWithdraw = define("user:successor:withdraw", "Withdrew the claim of {successor} on the repositories of user {scope}.")
	UserSuccessorRefuse   = define("user:successor:refuse", "Refused the claim of {successor} on the repositories of user {scope}.")
	UserSuccessorApprove  = define("user:successor:approve", "Approved the claim of {successor} on the repositories of user {scope}.")
	UserSuccessorDone     = define("user:successor:done", "Finished handing the repositories of user {scope} to {successor}.")

	RepositoryPublicAccess = define("repository:public_access:update", "Changed public access of repository {scope}: {access}.")

	RepositoryReportReaderAdd    = define("repository:report_reader:add", "Let user {person} read the private reports of repository {scope}.")
	RepositoryReportReaderRemove = define("repository:report_reader:remove", "Stopped user {person} reading the private reports of repository {scope}.")
	RepositoryFindingDismiss     = define("repository:finding:dismiss", "Dismissed finding {finding} of {source} in repository {scope}.")
	RepositoryFindingReopen      = define("repository:finding:reopen", "Opened finding {finding} of {source} in repository {scope} again.")

	// the scope is the hidden repository, the public one's administrators must not learn about the area
	PrivateAreaCreate       = define("repository:private_area:create", "Created private area {area} of repository {repository}, kept in {scope}.")
	PrivateAreaPersonSet    = define("repository:private_area:person:set", "Gave {person} the role {role} in private area {area} of repository {repository}, end date: {ends}.")
	PrivateAreaPersonRemove = define("repository:private_area:person:remove", "Removed {person} from private area {area} of repository {repository}.")
	PrivateAreaPublish      = define("repository:private_area:publish", "Published pull request {pull_request} of private area {area} to repository {repository} as {commit}.")
	PrivateAreaDelete       = define("repository:private_area:delete", "Deleted private area {area} of repository {repository}.")

	UserAccessTokenResponsible = define("user:accesstoken:responsible", "Made {person} responsible for access token {token} of user {scope}.")

	UserPackageVisibility         = define("user:package:visibility", "Package {package} of user {scope} is now {visibility} to people who can't read its repository.")
	OrganizationPackageVisibility = define("organization:package:visibility", "Package {package} of organization {scope} is now {visibility} to people who can't read its repository.")

	UserRunnerGroupRequired         = define("user:runnergroup:required", "Changed the repositories of user {scope} that may only use Actions runner group {runner_group} to [{repositories}].")
	OrganizationRunnerGroupRequired = define("organization:runnergroup:required", "Changed the repositories of organization {scope} that may only use Actions runner group {runner_group} to [{repositories}].")
	SystemRunnerGroupRequired       = define("system:runnergroup:required", "Changed the repositories that may only use instance-wide Actions runner group {runner_group} to [{repositories}].")

	EnvironmentCreate      = define("repository:environment:create", "Created environment {environment} in repository {scope}.")
	EnvironmentRules       = define("repository:environment:rules", "Changed rules of environment {environment} in repository {scope}.")
	EnvironmentValues      = define("repository:environment:values", "Changed values of environment {environment} in repository {scope}, set [{set}], removed [{removed}].")
	EnvironmentRollback    = define("repository:environment:rollback", "Restored revision {revision} of environment {environment} in repository {scope}.")
	EnvironmentDelete      = define("repository:environment:delete", "Deleted environment {environment} from repository {scope}.")
	EnvironmentTokenAdd    = define("repository:environment:token:add", "Created token {token} for environment {environment} in repository {scope}.")
	EnvironmentTokenRemove = define("repository:environment:token:remove", "Revoked token {token} of environment {environment} in repository {scope}.")
	EnvironmentApprove     = define("repository:environment:approve", "Approved run {run} to deploy to environment {environment} in repository {scope}.")
	EnvironmentReject      = define("repository:environment:reject", "Rejected run {run} deploying to environment {environment} in repository {scope}.")

	TaskAgentConnect    = define("repository:agent:connect", "Connected agent {agent} with workflow {workflow} to repository {scope}.")
	TaskAgentDisconnect = define("repository:agent:disconnect", "Disconnected agent {agent} from repository {scope}.")
	TaskAgentStart      = define("repository:agent:start", "Started agent {agent} on issue {issue} in repository {scope}.")
	TaskAgentStop       = define("repository:agent:stop", "Stopped agent {agent} on issue {issue} in repository {scope}.")

	PullRequestEnqueue           = define("pr:mergequeue:add", "Added pull request {pull_request} to the merge queue in repository {scope}.")
	PullRequestDequeue           = define("pr:mergequeue:remove", "Removed pull request {pull_request} from the merge queue in repository {scope}.")
	PullRequestAutoMergeSchedule = define("pr:automerge:schedule", "Scheduled auto-merge of pull request {pull_request} in repository {scope}.")
	PullRequestGitHubMerge       = define("pr:github_merge", "Asked GitHub to merge pull request {pull_request} of repository {scope}.")
	PullRequestAutoMergeCancel   = define("pr:automerge:cancel", "Cancelled auto-merge of pull request {pull_request} in repository {scope}.")
)
