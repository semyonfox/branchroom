# Private branches, issues and folders

A public repository can hold work that only named people see: an embargoed
security fix, a feature nobody should know about yet, or a folder of internal
notes. It uses the normal pages and the normal repository address. Everyone else
gets the same answers as before and can't tell that it exists.

Set `[branchroom] PRIVATE_AREAS = true` to allow it on the server. It stays off
for each repository until a repository admin opens **Settings > Private**, turns on
an area and names at least one person. The repository's **More** menu leads there too.

If more than one Cearta process serves the same database, set `[global_lock]
SERVICE_TYPE = redis`, so that two of them can't publish the same work at once.

## People

Each person can read, read and push, or read, push and publish, with an optional
end date. Only people can be named, not teams. A repository admin or organisation
owner nobody named doesn't see the area. To manage an area you need to be a
repository admin and one of its people. Site admins can manage every area.

Someone also loses access when they lose access to the public repository.

## Private branches

Branch names that start with `private/` go to the area. With more than one area,
use `private/<area>/<branch>`.

```sh
git switch -c private/parser-fix
git push -u origin private/parser-fix
```

People who may push can force push and delete these branches. Push private and
public branches separately. A commit in an area can't be pushed to a public branch
or tag, by anyone. That includes ordinary commits you haven't pushed publicly yet
when they are underneath a private branch, so push those first.

Git doesn't say who you are when it fetches a public repository over HTTPS, so a
plain clone only shows public branches. Use one of these:

- SSH
- `cearta clone OWNER/NAME`
- `git config http.https://git.example.com.proactiveAuth basic` with Git 2.46 or
  newer, plus `git config lfs.https://git.example.com.access basic` for LFS files

`git fetch --prune` without signing in removes your remote-tracking copies of
private branches. Your local branches stay.

LFS files on private branches stay in the area. Locking them isn't supported. With
SSH, uploading LFS files also needs push access to the public repository.

## Issues and pull requests

Private issues and pull requests appear above the public ones, with a lock. They
have their own numbers and are left out of every public list, count, feed, webhook
and search. Emails about them contain only a link.

## Tests

Workflows on private branches run only on runners registered for private areas.
Create a registration token on the server:

```sh
gitea actions generate-runner-token --scope cearta-private
```

The workflow sees `cearta-private/<key>` as `github.repository`, and has no
organisation or repository secrets. Leave runners you don't trust with every private
area on the server out of this scope.

## Publishing

Open the private pull request and choose **Publish**. Cearta squashes it onto the
public default branch, keeps the pull request author, and tests that commit in the
area. Start those tests with the same event as for a merge queue:

```yaml
on:
  push:
  merge_group:
```

Once all its checks pass, someone who may publish can publish exactly that commit.
The protection rules of the public branch apply as for a merge: who may merge,
required approvals, code owners and protected files. Approvals on the private pull
request count when that person's approval counts in public. The Publish page lists
what is missing before you make the commit, and nobody can skip it there, not even people who may push to that branch. It lands as
one commit whatever merge methods the repository allows. When a
team has to approve, one of its members needs access to the private area to do so.
If either branch moves, make a new commit and test it again. The branch name,
discussion and separate commits stay private.

`cearta pr publish` does the same from a terminal. The API has it under
`/repos/{owner}/{repo}/pulls/{index}/publication`, with the hidden repository that
`/repos/{owner}/{repo}/private-areas` lists.

## Private folders

A private folder is its own Git repository that belongs at one path, such as
`internal/notes`. `cearta clone` puts it there and tells Git to leave it out of
public commits. Without `cearta`, clone it with the command on the Private page.
Making a public folder private doesn't remove it from the public history.

## Private reports

Name people under **Private reports** to let any signed-in user report a problem
privately. Only the reporter and those people see it. It waits in their inbox until they
answer, and the answer reaches the reporter's inbox. Accepting a report opens a
private issue. A person can send 5 reports a day and a repository receives at most 10.

## What to know before you turn it on

- Each area with branches stores a full copy of the public repository.
- Direct storage links can keep working for up to five minutes after someone loses access.
- Server backups and `gitea dump` include private areas.
- Deleting the public repository deletes its areas.
- While the public repository is archived, its areas are read-only too.
- Issue, comment and run ids are shared by the whole server, so they skip when
  something private happens, as they do for private repositories.
- Someone who already has a private commit can tell that the server refuses it.
- If every admin leaves an area, a site admin has to name someone new.
