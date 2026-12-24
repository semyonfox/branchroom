# Keeping copies of outside packages

Three small services on the runner's machine can keep every npm package, Go module and Docker Hub image your builds download. Builds then carry on when npmjs.org, proxy.golang.org or Docker Hub is down, as long as each version has been downloaded once before.

They are [Verdaccio](https://verdaccio.org/) for npm, [Athens](https://docs.gomods.io/) for Go and the [Distribution registry](https://distribution.github.io/distribution/recipes/mirror/) for Docker Hub. Cearta's own package registry is separate and holds the packages you publish.

## Start them

Copy [`contrib/branchroom/package-proxy`](../../contrib/branchroom/package-proxy) to the machine the runner is on and start it:

```sh
docker compose up -d
```

They listen on `172.17.0.1`, Docker's own address on that machine, on ports 4873, 3000 and 5000. Other machines can't reach them there. To share them between runners, set `BIND` to an address of a private network. Anyone who can connect can download, and nobody can publish.

## Point the runner at them

Add `envs` to the `runner` section of the runner's `config.yaml`, with your own Cearta host in `GOPRIVATE`, and restart the runner:

```yaml
runner:
  capacity: 2
  envs:
    NPM_CONFIG_REGISTRY: http://172.17.0.1:4873/
    GOPROXY: http://172.17.0.1:3000
    GOPRIVATE: cearta.example.com
```

Workflows need no changes. `npm ci` uses the proxy even when the lock file names registry.npmjs.org.

`GOPRIVATE` makes Go fetch modules on that host straight from Cearta, so private code never passes through the shared proxy. For private npm packages, name Cearta's registry for your scope in the project's `.npmrc`:

```ini
@your-org:registry=https://cearta.example.com/api/packages/your-org/npm/
```

For Docker Hub images, add `"registry-mirrors": ["http://172.17.0.1:5000"]` to the engine's `daemon.json` and restart the engine.

## Before you rely on it

- Commit `package-lock.json` and `go.sum`. Without them a build asks for the newest versions, or for checksums from sum.golang.org, and needs the outside again.
- Run each build once to fill the proxies. A version nobody has downloaded still needs the outside.
- `actions/setup-node`, `actions/setup-go`, `apt-get` and images from other registries come from other places. Use a job image that already has the tools.
- These settings are a default, not a barrier. A workflow can still name another registry. To enforce it, block outgoing connections from job containers at the firewall.
- The Docker Hub copy keeps serving during an outage, but asks Docker Hub for permission when it starts. Don't restart it while Docker Hub is down.
- Back up the volumes if losing them would stop your builds.

It was tried on 24 December 2026 with runner 6.2.1, npm and Go 1.27. After one build, all outgoing connections from containers were blocked and the same build passed, also after restarting the npm and Go services. The Docker Hub service was tried on its own, without a Docker engine.
