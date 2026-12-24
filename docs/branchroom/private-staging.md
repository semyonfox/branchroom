# Private staging

Use the rehearsal for a screen share. It makes a new repository from fictional data,
with no external account, model or runner. Keep this instance on the local machine.
Use a private terminal on Linux, an unprivileged account, Git 2.43 or later except
2.43.1, and Python 3.9 or later with Linux pidfd support. The packaged binary is
for x86-64.

## Run the demo

In the unpacked release directory, check the files, then start the server.

```sh
sha256sum -c SHA256SUMS
python3 -B stage.py demo
```

From a source checkout, build with `TAGS=bindata make build` and run
`python3 -B contrib/branchroom/stage.py --binary ./gitea demo` instead.

Choose a new throwaway passphrase and keep the terminal open. Wait for the
sign-in link on `http://127.0.0.1:3488`. Sign in as `harbour` with that passphrase.
The links below are relative to `/harbour/training-planner`.

For the download walkthrough, open the repository's **Code** tab. Choose
**View downloads**, download **training-planner-1.0.zip** and unzip it. Open
**weekly-plan.html** in a browser. It works offline. Fill in a fictional session
and use **Print** to save a PDF. The source archive is separate.

For the review walkthrough, stay signed in as `harbour`.

1. Open `/issues/1`. A coach wants an attendance percentage that excludes cancelled
   sessions. Three branches point back to this task.
2. Follow the first pull request. **Pace** is the demo script acting for `rowan`.
   The script used the real MCP endpoint and a short-lived repository token.
   It revoked the token before printing the links. The attribution remains.
3. Open **Review stack**. Each change has its own diff. The first needs approval,
   the second depends on it and the last is a draft. No CI jobs have run.
4. On pull request 2, open **Files Changed**, choose **Review** and **Approve**.
   Merge with a merge commit and untick the option to delete the branch.
   Choose **Continue stack**, check the target and confirm **Change target**.
   The next change now needs its own approval on `main`.
5. In **Settings → Actions → Environments → staging**, show the branch and
   approval rules. The setup checked that the contributor could read a synthetic
   value, while the same contributor's agent token could list its name and
   received HTTP 403 for the value. No deployment took place.

Press Ctrl+C once and wait for shutdown. The demo removes its temporary directory
on normal exit. Run it again for a fresh rehearsal.

## Keep a separate staging instance

Use a new absolute path without spaces or URL escapes. Its parent must already exist.
This creates an empty, persistent site with one administrator called `owner`.

```sh
stage="$HOME/.local/share/branchroom-staging"
python3 -B stage.py init "$stage"
python3 -B stage.py start "$stage"
```

Sign in at `http://localhost:3487`. Use that hostname for passkeys. The demo
uses a separate host so the two sites keep their sign-in cookies apart.
Ctrl+C stops the process but keeps the data.
This version requires a fresh private-only directory. The launcher refuses
older profiles and leaves their data in place. Keep an older site with its original
launcher and binary until you have a separate, tested upgrade plan.
Restart with `start`. Never run `init` over existing data. The launcher checks
the directory permissions, configuration, key and database before starting.
If a check fails, restore the original files together. Keep the installation
path fixed. See [backup and recovery](operations.md#backup).

## Rehearse sharing

Use separate browser profiles on the same machine. In the persistent instance,
create a second test user and a private repository with a README. Give the user
**Read** access to the code. On **Branches**, copy the link next to a branch.
The second user can open it. A signed-out visitor must sign in.

To share with fewer people, open **Repository settings → Restricted workspaces** as the
owner. Create a restricted workspace, then choose **Set up workspace**. Enter the
second user's name, choose **Can clone** and save. Use **Copy workspace page
link**. The second user can now retrieve their clone URL. Other repository readers
have no access to that workspace without their own grants.

Remove the grant and try the page again. New requests lose access unless another
grant applies. Existing copies stay with their recipients. The ordinary branch
still opens until you remove repository access too.

## Share an app without sharing the code

Use a private repository owned by an organisation. Create a team for this
repository and give it **Read** access to **Releases** only. Leave **Code** off.
Check that members have no other access through a second team, a collaborator
role or ownership. Permissions add up.

Save a release as a draft, attach the file, review the files and notes, then publish.
For releases that can never change, turn on immutable releases in the repository's
**Releases** settings before you publish.
The team can read all published releases, including previews. A file you
attach yourself can contain source code.

Open the repository as a team member in a second browser profile. It should
open **Releases** with a **Download** button and no clone or source archive
options. Copy the file's own link for this version. **Copy latest download
link** follows the latest release if it still has a file with the same name.
Removing the member blocks future downloads unless another grant applies.

## Limits

Both modes bind to loopback over HTTP, require sign-in and enable push protection
without bypass. All repositories must stay private, including those created by an
administrator. Registration, device sign-in, SSH, mirrors, repository migration and
webhooks are disabled. Restricted workspaces use a separate store. The site key is stored
outside SQLite in the private instance directory. Keep that whole directory private.

Use synthetic data and a trusted machine. Other local processes can reach the
port, and the account running the server can read its files. The launcher does
not isolate the host or encrypt the disk. Do not forward the port, put it
behind a tunnel, attach a runner or load customer data for a demo.
See [environment security](environments.md#what-it-doesnt-protect-against) and
the [deployment requirements](operations.md#supported-deployment) before going further.
