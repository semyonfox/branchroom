# Pull request previews

A preview is a pair of running copies of a project: before, from the target branch, and after, from the pull request. The pull request shows both addresses. Cearta decides when a preview starts and ends, and two workflows in the repository do the work on your runner.

## Set it up

Add two workflows to the default branch, `preview-start.yml` and `preview-stop.yml`:

```yaml
# .gitea/workflows/preview-start.yml
on:
  workflow_dispatch:
    inputs:
      preview_id: {required: true}
      pull_request: {required: true}
      base_sha: {required: true}
      head_sha: {required: true}
concurrency: preview-${{ inputs.preview_id }}
jobs:
  start:
    runs-on: preview-host
    environment: preview
    steps:
      - run: ./start-pair.sh "$ID" "$BASE" "$HEAD" # your script
        env:
          ID: ${{ inputs.preview_id }}
          BASE: ${{ inputs.base_sha }}
          HEAD: ${{ inputs.head_sha }}
      - run: |
          curl --fail -X PUT "$GITHUB_API_URL/repos/$GITHUB_REPOSITORY/previews/${{ inputs.preview_id }}" \
            -H "Authorization: token ${{ github.token }}" -H "Content-Type: application/json" \
            -d '{"before_url": "https://before-1.preview.example.com", "after_url": "https://after-1.preview.example.com"}'
```

`preview-stop.yml` takes the same inputs and the same `concurrency` group, and deletes everything that belongs to `preview_id`. It has to succeed when there is nothing left to delete, because it is run again after a failure. The start workflow has to cope with leftovers of a failed start.

Both always run from the default branch, so a pull request can't change them. The code of the pull request does run on your preview host, so keep the host apart from everything else, use made-up data and put only what the preview needs in the `preview` environment.

The report can also carry `login_url`, an address that signs in as the preview's test user. It is stored encrypted, shown to signed-in people and left out of the API.

## Use it

- Select **Start preview** on the pull request, or add the label `preview`. Both need write access to Actions.
- For a pull request from a fork, or one pushed to `refs/for/`, only the button works, and it starts exactly the commit you were looking at. Read the changes first.
- A push, closing or merging the pull request, removing the label (also with all others at once) and **Remove preview** all remove the pair. After a push, start it again.
- The two workflow runs can't be re-run from the Actions page. Use the pull request to start or remove the pair.
- `GET /repos/{owner}/{repo}/pulls/{index}/preview` returns the state and both addresses.

## Limits

A repository has at most three previews at a time, and each is removed after 24 hours. Change this with `PREVIEW_LIMIT` and `PREVIEW_LIFETIME` in the `[actions]` section of `app.ini`.

If the stop workflow fails, it is tried up to five times over about half an hour. After that the pull request says that the preview could not be removed, and the preview counts towards the limit until a new try works.

Deleting a repository also deletes its stop workflow, so remove its previews first. The delete dialog in the repository settings says how many are left, but deleting through the API or the admin pages gives no warning. Give the preview host its own time limit as well, in case the runner is offline when a preview should end.
