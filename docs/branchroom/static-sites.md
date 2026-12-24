# Publishing a static site from a release

Cearta doesn't host websites. This workflow copies the site of a release to a web server you run elsewhere, over SSH. Give the site a domain of its own, away from Cearta's, so that its scripts can never reach anyone's Cearta session.

You need a [runner](ci-runners.md), a Linux web server with `rsync` 3.2.4 or later, and a repository whose releases include two files:

- `site.tar.gz`, the built site with `index.html` at its top level
- `SHA256SUMS`, with a line for `site.tar.gz`

```sh
tar -czf site.tar.gz -C dist .
sha256sum site.tar.gz > SHA256SUMS
```

Upload both while the release is still a draft, then publish it.

## Set up the web server

1. Create a user that owns the site's directory and nothing else.
2. On your own machine, make a key for it with `ssh-keygen -t ed25519 -N "" -f site-key`.
3. Add the public key to that user's `~/.ssh/authorized_keys` as one line. It can then write to this directory, and can't open a shell or read files back:

   ```text
   command="rrsync -wo /srv/site",restrict ssh-ed25519 AAAA...
   ```

   Some systems keep `rrsync` in `/usr/share/doc/rsync` or `/usr/lib/rsync`. Copy it to a directory on the `PATH`.

## Set up the repository

1. Under **Settings**, **Actions**, **Environments**, create `site` and set its branches to `refs/tags/v*`. Turn on approval if a person should confirm each publish.
2. Add its values, then delete your copy of the private key.

   | Name | Value |
   | --- | --- |
   | `SITE_SSH_KEY` | the private key |
   | `SITE_KNOWN_HOSTS` | the output of `ssh-keyscan -t ed25519 www.example.com`, after comparing it with the key on the server |
   | `SITE_TARGET` | the user and host with a colon at the end, such as `site@www.example.com:` |

3. Under **Settings**, **Tags**, protect `v*`. A tag brings its own copy of the workflow, so anyone who can create a matching tag can use the key.
4. Copy [`publish-site.yml`](../../contrib/branchroom/static-site/publish-site.yml) to the default branch, in the folder that already holds your workflows. With none yet, use `.gitea/workflows/`. A repository with that folder ignores `.github/workflows/`.

## What happens on a release

The workflow downloads both files, checks the archive against `SHA256SUMS` and copies the site. Files that aren't in the new release are removed from the server. A wrong or missing checksum stops it before anything is copied, and the old site stays up. Symbolic links in the archive are left out.

Pre-releases don't publish. A release whose tag doesn't start with `v` fails, because the environment refuses it.

To go back, open the run of the earlier release and run it again.

`SHA256SUMS` shows that the archive arrived as it was uploaded. It doesn't show who built it, since anyone who can edit the release can replace both files. Turn on immutable releases to stop that.

For a host that takes uploads another way, keep the first step and replace the second with the host's own command.
