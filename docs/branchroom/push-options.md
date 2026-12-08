# Open a pull request from `git push`

Push a branch over HTTPS or SSH with `merge_request.create` to open a pull request.

```sh
git push origin my-branch \
  -o merge_request.create \
  -o 'merge_request.title=Add import validation' \
  -o 'merge_request.label=needs review'
```

| Option | Effect |
| --- | --- |
| `merge_request.create` | Opens a pull request if the source and target do not already have one. |
| `merge_request.target=<branch>` | Selects the target in the repository receiving the push. If omitted, options use the source branch's sole open pull request in that repository, or use the default branch. |
| `merge_request.title=<title>` | Sets the title. New pull requests default to the tip commit's subject. |
| `merge_request.description=<description>` | Sets the description. New pull requests default to the tip commit's body. |
| `merge_request.draft` | Marks the pull request as a draft. |
| `merge_request.label=<name>` | Adds an existing repository or organisation label. Repeat the option for each label. Access tokens need `write:issue`. |
| `merge_request.auto_merge` | Schedules a merge once required checks and reviews pass. `merge_request.merge_when_pipeline_succeeds` is an alias. |
| `merge_request.remove_source_branch` | Requests source branch deletion with a new auto-merge schedule. Merge queues use the repository's branch deletion setting. |

You can leave out `merge_request.create` when updating an open pull request. Push options apply to each updated branch, up to 10 per push, and need a ref update to run. The push output shows the pull request URL and reports any options the server could not apply. Pull request permissions, branch protection and required checks still apply.

To open a pull request from a fork, follow the link in the push output to the base repository's compare page. Push options can still update a pull request within the fork.
