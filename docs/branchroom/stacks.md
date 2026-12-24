# Stacked pull requests

A stack is a line of changes where each pull request targets the one below it. Reviewers see one small diff per layer, and you can keep working on top while the lower layers are reviewed.

## Submit from your checkout

The `cearta stack` commands work in a Git, jj or Sapling checkout of a Cearta repository. They find the tool from the checkout, including jj repositories colocated with Git.

| Tool | One layer is | Branch name |
| --- | --- | --- |
| Git | a branch, built on the branch below | your branch |
| jj | a change, found by its change ID | its bookmark, or `push-` and the change ID |
| Sapling | a commit, cloned with `sl clone --git` | its bookmark, or `push-` and the commit hash |

From the top of your stack, run:

```sh
cearta stack submit
```

This pushes every layer and opens one pull request per layer, each targeting the layer below. The bottom one targets the default branch. The first line of the commit message becomes the title. Running it again only pushes what changed, and it never edits titles or descriptions after the pull request is opened.

To change a layer in the middle, amend it and run `cearta stack submit` again. jj and Sapling move the layers above it themselves. In Git, the layers above are rebased onto the amended branch for you. Use `cearta stack status` to see each layer, its pull request and the next step.

Add `--dry-run` to any command to see what it would push, open or retarget without changing anything.

## Merge and carry on

Merge the bottom pull request on the web, or run `cearta stack merge`. It merges at the head and target the server shows, so the merge fails if someone pushed since. Pass `--style squash` or another style, or leave it out for the repository default. If the target branch has a merge queue, the pull request joins it. Wait until it has landed before the next step.

Then run:

```sh
cearta stack sync
```

After a squash or rebase merge, the next layer still holds the original commits. `sync` rebases the remaining layers onto the default branch without them, retargets the next pull request and pushes. It deletes the merged Git branch, abandons the merged jj change or hides the merged Sapling commit. `jj undo` or `sl unhide` brings them back.

## When something gets in the way

Nothing is pushed unless every layer can be pushed. Pushes check the exact commit on the server, so a push from someone else is never overwritten. `submit` stops and names the branch. Fetch their commits, build your layer on them and submit again.

If a rebase hits a conflict:

- Git: no branch moves and your checkout stays as it was. Rebase the named branch yourself, then run the command again.
- jj: resolve with `jj resolve` and run the command again, or `jj undo`.
- Sapling: resolve, run `sl rebase --continue` and run the command again, or `sl rebase --abort`.

Deleting the branch of a merged layer moves the next pull request to the branch it merged into. Deleting the branch of an unmerged layer closes the pull request on top of it, because its commits never landed. It stays open if it still depends on open work, and then needs a new target. Restore the branch and reopen the pull request to carry on.

Protected branches, write access and fork rules apply as for any push. Pull requests from forks are never part of a stack.

## Rebase on the server

After a squash or rebase merge, the stack page offers **Rebase the rest of the stack**. It replays each remaining layer onto the target without the merged commits, retargets the next pull request and moves every branch in one push. If any layer conflicts, contains a merge commit or changed since you loaded the page, nothing moves. Rebase those stacks locally with `cearta stack sync`.

You need permission to update each layer's branch with a rebase. Approvals stay where the diff is unchanged and follow the branch's stale approval rules otherwise. Agents can use the `rebase_stack` [MCP tool](mcp.md).
