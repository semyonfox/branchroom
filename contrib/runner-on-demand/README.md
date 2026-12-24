# One container per job

`launcher.sh` runs every Actions job in a new container that is removed when the job ends. Each container holds a one-job runner, registered just before it starts, that takes a single job and then stops. No container gets a Docker socket or the registration token.

It uses the official runner, pinned by digest, and needs Docker and Bash on a Linux machine.

## Start it

1. On the runners page of the repository, organisation or site, open **Reusable token** and copy the token.
2. Save it where only root can read it:

   ```sh
   sudo sh -c 'umask 077 && cat > /etc/runner-on-demand.token'
   ```

   Paste the token, press Enter, then Ctrl+D.

3. Start the launcher as root:

   ```sh
   sudo INSTANCE_URL=https://cearta.example TOKEN_FILE=/etc/runner-on-demand.token ./launcher.sh
   ```

Run it under systemd or another supervisor to keep it running. Stopping it removes the job containers it started.

## Settings

| Variable | Default | |
| --- | --- | --- |
| `SLOTS` | `2` | Jobs that run at the same time. Each slot keeps one runner waiting. |
| `LABELS` | `ubuntu-latest:host` | The runner labels, `runs-on` must match them. |
| `JOB_IMAGE` | `docker.gitea.com/runner-images:ubuntu-latest` | The image a job runs in. |
| `JOB_LIMITS` | `--memory=4g --memory-swap=4g --cpus=2 --pids-limit=4096` | `docker run` flags that cap each job. |
| `STATE_DIR` | `/var/lib/runner-on-demand` | Where each slot keeps its runner registration. |

## Limits

- Jobs run directly in the job container, so `services:`, `container:`, Docker actions and `docker` commands fail. Use the Docker runner from **Add a runner** for those.
- Jobs share the machine's network.
- There is no cache server, so `actions/cache` never finds anything. Don't add one with `cache.external_secret`, a job could read it and write to the caches of other repositories.
- The reusable token stays valid until it is reset. Reset it on the runners page if the machine is lost.
