# Deploy

Deploy installs every app on a single Linux server from its GitHub releases, checks each one comes
up, and puts the previous version back when it does not. It is built for one owner running a handful
of self-hosted apps behind Caddy, and it has a small web page at `deploy.<your domain>` to watch and
steer it.

## What it does

- **Installs new releases by itself.** A published GitHub release (announced by a signed webhook, or
  found by a regular poll if the webhook never came) goes into a queue and is installed: a jar or
  binary is swapped in and its systemd unit restarted, or a tarball is unpacked into a folder for a
  static site.
- **Checks every install.** After a start the app's health address must answer (below HTTP 500)
  within its wait time, 60 seconds by default. If it does not, the previous release goes back on, the
  failed one is retried a few times with a growing pause before it waits for a person, and an
  alert goes out.
- **Deploys with no downtime.** An app can run as two copies of a systemd template unit
  (`<name>@a` and `<name>@b`, the second on its ports plus 5). The new release starts in the idle
  copy, Caddy is pointed at it once it answers, and only then is the old copy stopped.
- **One deploy at a time.** The server is assumed to be short on memory, so a single worker takes jobs
  oldest first. A newer release for an app that is already waiting replaces the older one, and
  Deploy's own release always goes last, because installing it restarts Deploy.
- **Updates itself safely.** Before Deploy restarts into its own new release it starts a small
  separate checker; if the new binary has not answered with the new version in time, the checker puts
  the old one back.
- **Rollback, pause and resume.** Any release that went live can be put back on with one tap, and the
  app is then held there until you press Resume. A rollback is refused when the code in between changed
  how the app stores its data, since older code may not read the newer layout.
- **Shows every push on its way.** The Overview follows each push from build to release to live, with
  how long each leg took; Activity counts pushes that went live or failed over the last 7 days against
  the 7 before.
- **Takes an app out of service** (stop, no autostart, its installed build removed) without touching
  the unit file, the Caddy block or the app's data, so Redeploy brings it straight back.
- **Stays within GitHub's limits.** Requests use ETags so unchanged answers are free, and once the
  hourly limit is hit every call pauses until GitHub's reset time.
- **Checks release files.** When a release ships a `<asset>.sha256` file next to its asset, the
  download is checked against it. If the release was built on the same server, the local copy is used
  instead of downloading it again, but only if it has the same SHA-256.

## How it works

- One Go binary with no outside dependencies and no database. The page (`static/`) is built into the
  binary.
- Its state is a JSON config file (`deploy-config.json`, mode 0600) in its data folder, plus a few
  small marker files next to each app's installed file (`.deployed-tag`, `.failed-tag`,
  `.hold-tag`, `.active-slot` and so on) and a JSON-lines record of every finished push.
- It serves the page on `127.0.0.1:8202` (put Caddy or another reverse proxy in front) and a second,
  loopback-only port `127.0.0.1:8203` with `/ready` and `/state`, which local scripts and a dashboard
  can read. That port refuses anything that came through a proxy or a browser.
- It runs as root, because it replaces files under other services and calls `systemctl` and
  `systemctl reload caddy`.
- It talks to GitHub's REST API (releases, Actions runs, commits) with a token from its config.
- Sign-in is not handled here: Deploy asks a separate sign-in service who the cookie belongs to
  (`GET /api/me`) and lets in only the owner. Every route declares the privilege it needs, or is
  marked public (`/version`, the icons and manifest, the signed webhook, `/logout`); a test fails
  the build otherwise.
- Alerts go first to a local dashboard's notification inbox (`127.0.0.1:8201/notify`) and, if no
  phone took them, to an ntfy topic.
- A small switch file (its path is in `engine/mode.go`) says which app is in charge of deploys. Unless
  it says `deploy`, Deploy only watches: it reads everything as usual and logs each deploy it would
  have done, but writes nothing and sends no alerts. This exists so a deployer can be moved between
  apps without a gap.

## Running it

You need Go 1.27.5 or newer (see `go.mod`) and, to really install anything, a Linux server with
systemd.

```
git clone https://github.com/<owner>/deployer
cd deployer
go vet ./... && go test ./...
go build -o deploy .
```

The release workflow builds a static Linux binary named per processor (for example
`deploy-linux-amd64`) and sets the version and repo at link time:

```
CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=v1 -X main.repo=<owner>/deployer" -o deploy .
```

To try it on your own machine:

```
BASE_DOMAIN=example.org DEPLOY_DIR=./data ./deploy
```

On its first run it writes a starting config into `DEPLOY_DIR`. `http://127.0.0.1:8202/version`
answers straight away; the page itself sends you to the sign-in service at `auth.<domain>`, so it
needs that service running. On a server, run it as a systemd unit named `deploy.service` (Deploy looks for its
own unit by that name), put the switch file in place, and add the GitHub token, the webhook secret
and your apps on the Settings and Apps tabs. Point a GitHub webhook (releases, pushes and
workflow jobs) at `https://deploy.<your domain>/hooks/github` with the same secret.

## Settings

Environment variables:

| Name | What it does | Default |
|---|---|---|
| `BASE_DOMAIN` | Your domain (required). Deploy is `deploy.<domain>`, the sign-in `auth.<domain>`. | none |
| `DEPLOY_DIR` | Deploy's data folder: its config, records and its own binary. | a fixed system folder, see `engine/config.go` |
| `DEPLOY_REPO` | The GitHub repo (`owner/name`) Deploy itself is released from. | the repo set at build time |
| `AUTH_ME_URL` | Where the sign-in service answers who is signed in. | `http://127.0.0.1:8209/api/me` |
| `NTFY_URL` | An ntfy topic for alerts no phone took. Empty: such alerts are only logged. | empty |
| `BUILD_RUNNER_RUN` | Run folder of a self-hosted build runner on the same server; Deploy drops a file in its `wake` folder the moment GitHub queues a build. | `/run/build-runner` |

The config file, edited from the page:

| Field | What it does |
|---|---|
| `github_token` | Token used for every GitHub request. |
| `webhook_secret` | Secret GitHub signs its webhook deliveries with. |
| `watchdog_enabled` | Switches an optional separate build-watchdog unit on or off. |
| `services` | The apps: `name`, `repo` (`owner/name`), `unit`, `kind` (`jar`, `binary` or `tarball`), `target` (the file it runs, or the folder a tarball unpacks into), `asset_pattern` (a regex for the release file), `health_url`, `public_url`, `health_wait_sec`, `enabled`, and for two-copy apps `slots`, `upstream` and `handover`. |

## Licence

MIT, see LICENSE.
