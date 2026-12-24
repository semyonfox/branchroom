// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package audit

var (
	UserSignIn             = define("user:signin", "User {scope} signed in.")
	UserSignInRemembered   = define("user:signin:remembered", "User {scope} was signed in again by a remembered sign-in.")
	UserSignInFailPassword = define("user:authentication:fail:password", "Failed password sign-in for user {scope}. Repeats within a minute are left out.")
	UserOffboard           = define("user:offboard", "Ended all access of user {scope}. Kinds of access that could not be ended: {failed}.")

	RepositoryPublicAccess = define("repository:public_access:update", "Changed public access of repository {scope}: {access}.")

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
	PullRequestAutoMergeCancel   = define("pr:automerge:cancel", "Cancelled auto-merge of pull request {pull_request} in repository {scope}.")
)
