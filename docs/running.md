# Running the daemon

One daemon serves one repo.
It runs in the image the `Dockerfile` builds, as the `issuedog` user, and runs Claude and the verify commands as the `agent` user, behind a firewall and an egress proxy.

## What the daemon needs

| Setting | Meaning |
|---|---|
| `ISSUEDOG_REPO` | The repo, as `owner/name` |
| `ISSUEDOG_APP_ID`, `ISSUEDOG_INSTALLATION_ID` | The GitHub App and its installation on the repo's owner |
| `ISSUEDOG_HUB_URL` | The hub a hub-connected daemon takes its installation tokens from, in place of the App's ID, its installation ID and its key; see [Running against the hub](#running-against-the-hub) |
| `ISSUEDOG_HUB_TOKEN` | With `ISSUEDOG_HUB_URL`, the worker token the hub issued for the repo; when unset, the daemon reads `hub-token` in the state directory |
| `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY` | Claude's credential; exactly one |
| `ISSUEDOG_WORK_DIR` | Where the clone and the runs go; `/work` when unset |
| `ISSUEDOG_STATE_DIR` | Where the App's key or the worker token, the lease and the run results go; `/state` when unset |
| `ISSUEDOG_RUN_DIR` | Where each run's context files go; `/run/issuedog` when unset |
| `ISSUEDOG_AGENT_USER` | The user Claude and the verify commands run as; `agent` when unset |
| `ISSUEDOG_AGENT_HOME` | That user's home; `/home/agent` when unset |
| `app-key.pem` in the state directory | The App's private key, stored once with `issuedog key import < app-key.pem` |
| `hub-token` in the state directory | With `ISSUEDOG_HUB_URL` and no `ISSUEDOG_HUB_TOKEN`, the worker token, stored once with `issuedog hub import < worker-token` |

The image sets none of the five directory and user variables, so it uses the defaults; a host install sets them to place things elsewhere.
The key, the worker token and the other tokens are never written to a checkout and never reach a run's environment, except Claude's credential, which a run of Claude needs.

## Running the image

The `Makefile` has a recipe for each step. They need Docker.
`make image`, `make run`, `make shadow` and `make sandbox-test` build and run this repo's `Dockerfile` only, from a checkout of issuedog, which is how issuedog itself is developed.
A repo that needs its own image runs the published one with `docker` in its own checkout instead; see [A repo's own image](#a-repos-own-image).
[Writing a repo's own image](#writing-a-repos-own-image) says what such an image must keep for a run to work, with a throwaway PostgreSQL for each run as the worked case.

1. Write the settings above to `.env` in the checkout, one `NAME=value` per line with no quotes.
   Git and the image's build context both leave that file out.
   `ENV_FILE=path` names another file.
2. Store the App's key in the state volume, once, then delete the downloaded file:
   `docker run --rm -i --cap-add NET_ADMIN -v issuedog-state:/state issuedog key import < app-key.pem`
3. `make image` builds the image as `issuedog`, with any [extra tools](#extra-tools-in-the-image) `image.conf.yaml`, `local.conf.yaml` and the settings file name.
4. `make shadow ISSUES=12,15` builds it and makes a [shadow run](#a-shadow-run) in the foreground.
   Without `ISSUES` it takes every open issue.
   `CONFIG_BRANCH=name` takes the config from that branch.
5. `make run` builds it and starts the daemon in the background, as the container `issuedog`.
   Docker starts it again when it stops with an error.
   A daemon that is running already is stopped and replaced.
   `make logs` follows it, and writes what it logs to `logs/live.out` too; `make stop` stops it.
6. `make update` updates the running daemon to the latest `main` without a rebuild; see [Updating a running container](#updating-a-running-container).
   To run the daemon without the image, see [Installing with go install](#installing-with-go-install) and [Running on a host](#running-on-a-host).

The daemon keeps its clone and its runs in the volume `issuedog-work`.
A shadow run has its own, `issuedog-shadow-work`, so it can run beside the daemon.
Both read the key from `issuedog-state`.
Both run on the Docker network `issuedog`, which `make run` and `make shadow` create when there is none, so a service in another container can be reached; see [Reaching a service in another container](#reaching-a-service-in-another-container).

`NAME` names the daemon, and is `issuedog` when unset.
The container is `$NAME` and the shadow run's `$NAME-shadow`, and the volumes are `$NAME-state`, `$NAME-work` and `$NAME-shadow-work`.
For any other name the settings file is `$NAME.env` and `make logs` writes to `logs/live-$NAME.out`; `ENV_FILE=path` still names another settings file.
`make run`, `make shadow`, `make logs` and `make stop` each take it: `make run NAME=other`.

## A repo's own image

A repo's own image is the way to add a tool that is neither a Debian package nor a Go module, which the [extra tools](#extra-tools-in-the-image) lists can't name.
It is built on issuedog's published image, `ghcr.io/mertenvg/issuedog`, which is tagged with each release and as `latest`.
When the package isn't public, `docker login ghcr.io` first, with a token that can read packages.

The repo holds the image's `Dockerfile` at `.issuedog/Dockerfile`, starting `FROM ghcr.io/mertenvg/issuedog:<tag>`.
Anything it copies in sits beside it in `.issuedog/`, which is the build context; that directory is in the repo, so no credential goes there.

The published image carries no extra tools.
It is built from this repo's checkout, whose `image.conf.yaml` lists none, and `local.conf.yaml` and the settings file's `IMAGE_APT_PACKAGES` and `IMAGE_GO_TOOLS` reach only an image built from a checkout of issuedog.
So a derived `Dockerfile` installs the Debian packages and Go tools it needs itself, with `apt-get` and the image's own Go, while it is still root, beside its other tools:

```dockerfile
FROM ghcr.io/mertenvg/issuedog:latest
USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends postgresql-client \
 && rm -rf /var/lib/apt/lists/*
RUN HOME=/tmp/go-install GOPATH=/tmp/go-install/go GOCACHE=/tmp/go-install/cache GOTOOLCHAIN=local GOBIN=/usr/local/bin \
    go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6 \
 && rm -rf /tmp/go-install
# A tool that is neither, kept in .issuedog/ beside this file.
COPY --chmod=0755 mytool /usr/local/bin/mytool
USER issuedog
```

Tools go in `/usr/local/bin`, `/usr/bin` or `/bin`, an agent run's fixed `PATH`, and `USER issuedog` comes last, since nothing in the container runs as root.
[Writing a repo's own image](#writing-a-repos-own-image) says all it must keep.

The image is built in the repo's own checkout, with no clone of issuedog; `<name>` is the repo's name, `shop` for `acme/shop` below:

```
docker build -t issuedog-shop .issuedog
```

Each step below is a `docker` command that does what the `Makefile` recipe of that name does in [Running the image](#running-the-image), with the daemon's default names.

1. Write the settings in [What the daemon needs](#what-the-daemon-needs) to a file outside the checkout, such as `~/issuedog.env`, one `NAME=value` per line with no quotes, so it stays out of git and out of the image's build context.
2. Store the App's key in the state volume, once, then delete the downloaded file:

   ```
   docker run --rm -i --cap-add NET_ADMIN -v issuedog-state:/state issuedog-shop key import < app-key.pem
   ```

3. Create the network `issuedog` when there is none, as `make run` and `make shadow` do ([Reaching a service in another container](#reaching-a-service-in-another-container)):

   ```
   docker network inspect issuedog >/dev/null 2>&1 || docker network create issuedog
   ```

4. A shadow run, as `make shadow`, in the foreground; `-issues` limits it, and `-config-branch name` takes the config from that branch:

   ```
   docker run --rm --name issuedog-shadow --cap-add NET_ADMIN --network issuedog --env-file ~/issuedog.env \
     -v issuedog-state:/state -v issuedog-shadow-work:/work issuedog-shop -shadow -issues 12,15
   ```

5. A run, as `make run`: stop and remove a container named `issuedog` when one runs already, then start the daemon in the background:

   ```
   docker stop issuedog && docker rm issuedog
   docker run -d --name issuedog --restart unless-stopped --cap-add NET_ADMIN --network issuedog --env-file ~/issuedog.env \
     -v issuedog-state:/state -v issuedog-work:/work issuedog-shop
   ```

6. `docker logs -f issuedog` follows it, as `make logs`, and `docker stop issuedog` stops it, as `make stop`.
7. An update, as `make update` ([Updating a running container](#updating-a-running-container)):

   ```
   docker exec issuedog go install github.com/mertenvg/issuedog/cmd/issuedog@main
   docker restart issuedog
   docker exec issuedog issuedog --version
   ```

   It works on a derived image as on the plain one, since Go stays in it.

A new base image is taken by pulling it, building the derived image again and replacing the container:

```
docker pull ghcr.io/mertenvg/issuedog:latest
docker build -t issuedog-shop .issuedog
docker stop issuedog && docker rm issuedog
docker run -d --name issuedog --restart unless-stopped --cap-add NET_ADMIN --network issuedog --env-file ~/issuedog.env \
  -v issuedog-state:/state -v issuedog-work:/work issuedog-shop
```

For a release tag in place of `latest`, change the `FROM` line to it and pull that tag.
The volumes keep the key, the clone and any binary an update installed, which the rebuilt image still hands over to until it is removed.

## More than one daemon on one machine

One daemon serves one repo, so a second repo needs a second daemon.
It runs beside the first under its own `NAME`, and has its own:

- **settings file**, `other.env` for `NAME=other`, with its own `ISSUEDOG_REPO`.
  Git and the image's build context leave out `.env` but not `other.env`, so keep it out of commits, or keep it outside the checkout and name it with `ENV_FILE=path`;
- **state volume**, `other-state`, which holds the App's key, the lease and the run results;
- **work volume**, `other-work`, which holds its clone and its runs, and `other-shadow-work` for its shadow runs.

One App serves both repos.
When both are under one owner, one installation of it on that owner covers both, if it is given access to both, and both settings files name it.
Repos under different owners need an installation on each owner, and each settings file names its own `ISSUEDOG_INSTALLATION_ID`.

The key goes into each state volume once:

```
docker run --rm -i --cap-add NET_ADMIN -v other-state:/state issuedog key import < app-key.pem
```

Then `make run NAME=other` starts the second daemon, `make logs NAME=other` follows it and `make stop NAME=other` stops it.
`make run NAME=other` replaces a running `other` and leaves `issuedog` alone.

Two daemons that use the same Claude credential share its usage pool, and each runs of Claude whenever it has work.
When a run hits the usage limit, the daemon that made it makes no more runs of Claude, in either of its loops, until the reset time in the limit's message, or, when it names none, for its own backoff, which starts at 15 minutes and doubles with each limit in a row up to 2 hours.
Its merge queue, which runs no Claude, goes on meanwhile.
The other daemon doesn't hear of it: it finds the limit when its own next run hits it, and then waits the same way.
There is no rule between them: neither waits for the other, and neither holds back to leave the other room ([decisions](decisions.md), 131).
To give each repo a pool of its own, give each daemon its own credential.

## Running against the hub

A hub holds the App's key for the daemons it serves, and issues each a worker token for its repo alone.
A daemon connected to it needs neither the App's key nor its IDs.
It asks the hub, with the worker token as a bearer token, for the App's slug, its installation and the token's repo, once at startup, and for each installation token, which it uses for the API, git fetches and pushes as it would one the key minted, asking for a new one shortly before the last one expires.
The startup log names the hub, where the worker token came from, and the slug and the installation the hub gave.

Its settings are those in [What the daemon needs](#what-the-daemon-needs), with `ISSUEDOG_HUB_URL` in place of `ISSUEDOG_APP_ID` and `ISSUEDOG_INSTALLATION_ID`, and the worker token in place of the key: `ISSUEDOG_HUB_TOKEN` in the settings file, or `hub-token` in the state volume, stored once:

```
docker run --rm -i --cap-add NET_ADMIN -v issuedog-state:/state issuedog hub import < worker-token
```

`hub import` trims the whitespace around the token and refuses an empty one, which leaves a stored token in place; `-path` names another file.
The daemon reads `hub-token` with the checks it makes of the key: a regular file owned by its own user, with no access for group or others.
When `ISSUEDOG_HUB_TOKEN` is set, the daemon takes it and reads no file; a key left in the state volume isn't read either.
Then `make shadow` and `make run` work as with the key, as does the plain `docker` command:

```
docker run -d --name issuedog --restart unless-stopped --cap-add NET_ADMIN --network issuedog --env-file .env \
  -v issuedog-state:/state -v issuedog-work:/work issuedog
```

Startup stops with an error that names both sides when `ISSUEDOG_HUB_URL` is set with `ISSUEDOG_APP_ID` or `ISSUEDOG_INSTALLATION_ID`, when there is neither `ISSUEDOG_HUB_TOKEN` nor `hub-token`, and when the hub names another repo for the worker token than `ISSUEDOG_REPO`, ignoring case, as GitHub does.

The hub's installation tokens reach the daemon's own repo alone, so a hub-connected daemon can't reach the repos beside its own.
A config whose `repos` lists any is an error, at startup and on each pass, as a config that doesn't parse is; the same config is fine for a daemon on the App's key.

When the hub refuses the worker token, as once it is revoked, the daemon stops at its next request to the hub with an error that names the hub's answer, and exits 1.
It asks the hub when its installation token nears its expiry, so a revoked worker stops within the hour.
Docker starts it again, and it stops at startup until it has a worker token the hub takes.

## Writing a repo's own image

A repo's own image, at `.issuedog/Dockerfile` ([A repo's own image](#a-repos-own-image)), adds tools on top of issuedog's.
Everything else a run relies on comes from issuedog's image, so the derived one must keep it:

- **`FROM ghcr.io/mertenvg/issuedog:<tag>` first.**
  The users, the directories, the daemon's binary and the tools a run needs are all in issuedog's image; an image built from anything else lacks them.
- **Tools in `/usr/local/bin`, `/usr/bin` or `/bin`.**
  A verify command, `app.start` and a run of Claude get `/usr/local/bin:/usr/bin:/bin` as their `PATH` and nothing else from the container's environment, so an `ENV` in the `Dockerfile` reaches no run.
  A tool that needs a variable gets a wrapper script in `/usr/local/bin` that sets it, as the image's `mcp-server-playwright` does.
- **Tools owned by root, readable and executable by all, and writable by neither `issuedog` nor `agent`**, as `COPY` and `apt-get` leave them; no `--chown`.
  A tool `agent` could write could be changed by one run for the next, or for the daemon.
- **No file with capabilities or a setuid or setgid bit added.**
  The daemon's binary is the only file with capabilities, so a run, which gets none, can't reach past the firewall or become another user.
- **`USER root` only while installing, and `USER issuedog` last.**
  Nothing in the container runs as root, and the daemon must start as `issuedog`.
- **Left alone:** the entrypoint, which starts the daemon under `tini`; `HOME`, `ISSUEDOG_UPDATE_BIN` and `ISSUEDOG_IMAGE_VERSION`, which [`make update`](#updating-a-running-container) and `issuedog --version` rely on; `/usr/local/bin/issuedog`, whose owner, mode and capabilities a `chown` or a copy would lose; and `/work`, `/state`, `/run/issuedog` and `/home/agent`, whose owners and modes keep the daemon's files from `agent` and each run's from the next.
- **No service started by the image itself.**
  The entrypoint starts only the daemon, and a run that needs a server starts its own on loopback, as below; one shared server would be shared by overlapping runs.
- **No credential in `.issuedog/`.**
  It is the build context and is in the repo, and whatever the image holds, a run can read.

`make sandbox-test` checks issuedog's own image: its user and entrypoint, that it starts only with `NET_ADMIN`, and, in `sandbox/test.sh`, the users, the directories, the daemon's binary as the only file with capabilities, and what a run gets.
It builds this checkout's `Dockerfile` only ([decisions](decisions.md), 146), so a derived image is checked with the same steps run on it by hand, in the repo's checkout, with `sandbox/test.sh` from issuedog at the tag the `FROM` line names, or `main` for `latest`:

```
gh api -H 'Accept: application/vnd.github.raw' 'repos/mertenvg/issuedog/contents/sandbox/test.sh?ref=main' >/tmp/sandbox-test.sh
docker image inspect --format '{{.Config.User}} {{json .Config.Entrypoint}}' issuedog-shop
docker run --rm --cap-add NET_ADMIN issuedog-shop --version
docker run --rm issuedog-shop --version
key=$(mktemp) && openssl genrsa 2048 >"$key" && chmod 0644 "$key"
docker run --rm --user root --cap-add NET_ADMIN --entrypoint /bin/sh \
  -v /tmp/sandbox-test.sh:/test.sh:ro -v "$key:/test-key.pem:ro" issuedog-shop /test.sh
rm -f "$key"
```

The inspect prints `issuedog ["/usr/bin/tini","-s","--","/usr/local/bin/issuedog"]`, the first run prints the versions, the second fails for want of `NET_ADMIN`, and the script ends with `All checks passed.`
The script runs as root only so it can act as each user, as in `make sandbox-test`.

### A throwaway PostgreSQL for each run

A repo whose tests need a PostgreSQL of their own, rather than one shared from another container ([Reaching a service in another container](#reaching-a-service-in-another-container)), installs the server in its image and starts one for each command.
The image installs it as root, with no cluster of its own, and links the three binaries the script below uses onto a run's `PATH`:

```dockerfile
FROM ghcr.io/mertenvg/issuedog:latest
USER root
RUN mkdir -p /etc/postgresql-common/createcluster.d \
 && echo 'create_main_cluster = false' >/etc/postgresql-common/createcluster.d/no-main-cluster.conf \
 && apt-get update \
 && apt-get install -y --no-install-recommends postgresql \
 && rm -rf /var/lib/apt/lists/* \
 && ln -s /usr/lib/postgresql/*/bin/initdb /usr/lib/postgresql/*/bin/postgres /usr/lib/postgresql/*/bin/pg_isready /usr/local/bin/
USER issuedog
```

A script in the repo, `.issuedog/with-postgres`, committed as executable (`git add --chmod=+x`), runs a command with a server made for it:

```sh
#!/bin/sh
# with-postgres command [arg...] runs the command with a PostgreSQL of its
# own, made for it and removed when it ends, at the URL in DATABASE_URL.
set -eu
[ $# -gt 0 ] || { echo "usage: with-postgres command [arg...]" >&2; exit 2; }

# The data and the socket, in a directory of this command's own under the
# run's TMPDIR.
dir=$(mktemp -d "${TMPDIR:-/tmp}/postgres.XXXXXX")
pid=
stop() {
	status=$?
	if [ -n "$pid" ]; then
		kill -INT "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -rf "$dir"
	exit "$status"
}
trap stop EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

initdb --no-sync --auth=trust --username=postgres --encoding=UTF8 --no-locale \
	-D "$dir/data" >"$dir/initdb.log" 2>&1 || { cat "$dir/initdb.log" >&2; exit 1; }
# postgres itself, in the background, so it stays in this command's process
# group; listening on a socket in $dir only, with TCP off.
postgres -D "$dir/data" -k "$dir" -c listen_addresses= -c fsync=off >"$dir/postgres.log" 2>&1 &
pid=$!
until pg_isready -q -h "$dir"; do
	kill -0 "$pid" 2>/dev/null || { cat "$dir/postgres.log" >&2; exit 1; }
	sleep 0.1
done

DATABASE_URL="postgresql:///postgres?host=$dir&user=postgres" "$@"
```

A verify command and the app both go through it:

```yaml
verify:
  commands:
    - .issuedog/with-postgres npm test
app:
  start: .issuedog/with-postgres npm run dev
  url: http://127.0.0.1:3000
```

It ends with the command's exit status, and the trap stops the server and removes its data whether the command passes, fails, or the script gets `SIGHUP`, `SIGINT` or `SIGTERM`.
It is shaped so because of how a run executes a command:

- **`TMPDIR` is under the run's own HOME**, which the daemon makes empty for the run and removes after the verify commands, or after the verifier's run for the app.
  So the data never outlives the run, even when the trap can't run.
  A run of Claude gets no `TMPDIR`, so when one runs the script itself, as the implementer runs the verify commands, the directory is made under `/tmp`, and only the trap removes it.
- **Two runs may overlap**, such as a conversation turn beside a build ([work.md](work.md#runs-that-overlap)), and either may run the tests, so nothing may be shared or fixed: the data and the socket are in a directory `mktemp` made for this command, and with TCP off the server holds no port, so it can't clash with another run's server or with a relay of [`network.services`](#reaching-a-service-in-another-container).
- **A command that runs past `verify.command_timeout` has its process group killed** with `SIGKILL`, as the app's group is when the verifier's run ends, and the daemon kills what the command left in it.
  A trap can't catch `SIGKILL`, so the server must be in that group to die with it: the script starts `postgres` itself in the background, which keeps it there.
  `pg_ctl start` would put it in a session of its own, beyond the kill.
- The server's output goes to a file in its directory, so a server that outlives the command can't hold the command's output open.

A Unix socket's path has a limit of 107 bytes, which a run's `TMPDIR` under `/work/runs` stays well within; a host install with a long `ISSUEDOG_WORK_DIR` may need a shorter `mktemp` template.

## Reaching a service in another container

A repo's verify commands may need a service that runs in a container of its own, such as a PostgreSQL.
Say one already runs:

```
docker run -d --name db -e POSTGRES_PASSWORD=test postgres:17
```

1. `make run` starts the daemon on the Docker network `issuedog`, and creates the network when there is none.
2. `docker network connect issuedog db` puts the database's container on that network too.
3. `.issuedog/config.yaml` names the service in [`network.services`](config.md):

   ```yaml
   network:
     services: [db:5432]
   ```

4. A verify command connects to it on loopback:

   ```yaml
   verify:
     commands:
       - DATABASE_URL=postgres://postgres:test@127.0.0.1:5432/postgres go test ./...
   ```

A container that doesn't run yet can be started on the network instead of connected to it: `docker run -d --name db --network issuedog -e POSTGRES_PASSWORD=test postgres:17`.

It works because the daemon relays the service: it listens on `127.0.0.1:5432` as its own user and forwards each connection to `db:5432`, resolving `db` through the DNS Docker gives the network ([Startup](#startup)).
A run reaches only loopback, and the firewall lets `agent` reach loopback, so a run connects to `127.0.0.1:5432` as to a local database.

- The network is created by the first `make run` or `make shadow` and outlives the daemon's container, so a service joins it once, and `docker network connect` restarts nothing.
- One network serves every daemon on the machine, whatever `NAME` is.
- Nothing couples the two containers.
  The service's container can run before the daemon ever starts, and can be started, stopped or recreated at any time; the daemon resolves its name when a connection comes.
  A restart of the daemon by `make run`, `make update` or Docker itself needs nothing by hand.
- A change to `network.services` takes effect on the next pass after it merges, so a service added later needs only its entry, and nothing restarts.
- An entry is added as any config change is: through an issue the daemon works into a pull request on `.issuedog/config.yaml`, which the default `attention` rule flags for a closer look, so nobody edits a file by hand.
- The host is the container's name, or a name given with `--network-alias`.
- Runs can overlap, and overlapping runs share the database, so tests must use a database or schema of their own.
- The password is a throwaway one, for a test database only, since the config is in the repo.
- A run's own loopback servers must not use the service's port, which the relay holds.
- A [shadow run](#a-shadow-run) needs no service, since it runs no verify commands.

## Extra tools in the image

A repo's verify commands or runs may need tools the image doesn't carry, such as `psql` or `protoc`.
Three layers name them, each with the same two lists: Debian packages, installed with `apt-get`, each a name with an optional `=version`; and Go tools, each as `module@version`, installed with `go install` and the image's own Go into `/usr/local/bin`.

1. `image.conf.yaml` at the root of the checkout the image is built from, tracked in git:

   ```yaml
   apt_packages: [postgresql-client]
   go_tools: [google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6]
   ```

   This repo's own holds both lists empty, as an example of the format.
2. `local.conf.yaml` beside it, the host's override, which `.gitignore` keeps out of git and the image's build context keeps in.
   It has the same two keys.
3. Two lines in the daemon's settings file (`.env`, `$NAME.env` or `ENV_FILE`), each a space-separated list:

   ```
   IMAGE_APT_PACKAGES=postgresql-client protobuf-compiler
   IMAGE_GO_TOOLS=google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
   ```

Each file may hold `apt_packages` and `go_tools` and nothing else, and either key may be missing.
The files sit at the repo root, not in `.issuedog/`, because they are the image's configuration, not the daemon's: the daemon never reads them, nor the settings-file lines, and reads `.issuedog/config.yaml` from the served repo on each pass as [config.md](config.md) says.

Each list is merged in that order, starting with `image.conf.yaml`'s entries: each entry of the next layer that names something new is appended, and one that names something already in the list replaces it in place, with the later layer's text.
A Go tool is named by its module path, before `@`, so the later layer's version wins whichever is higher; nothing compares versions.
A Debian package is named by its name, before any `=`.
So `a, b, c` in `image.conf.yaml` and `c, d, e` in `local.conf.yaml` install `a, b, c, d, e`; and `a, b` in `image.conf.yaml`, `b, c` in `local.conf.yaml` and `c@v2, d` in the settings file install `a, b, c@v2, d`.
A missing file, a missing key, or an empty or missing settings-file line adds nothing, and with nothing named anywhere the image is built as before.

The image build reads the two files from the root of the build context, so `make image`, `make run`, `make shadow` and a plain `docker build .` all pick them up with no build argument.
The settings-file lines reach the build as the build arguments `IMAGE_APT_PACKAGES` and `IMAGE_GO_TOOLS`, which `make image`, `make run` and `make shadow` pass and a plain `docker build .` leaves empty.
The build stage merges the lists with `cmd/imageconf`, and the runtime stage installs them; neither file is copied into the image.
A Go tool without `@version`, an entry that is empty or holds whitespace, an unknown key, or a file that isn't valid YAML fails the build, and the message names the file or the settings line and the key or entry.

The tools are installed when the image is built because nothing can be installed during a run: nothing in the container runs as root, and a run sits behind the firewall and the egress proxy.
A change to either file or to the settings-file lines takes effect when the image is built again, as `make run` does.
Each daemon bakes in its own lists, and its tools are there for every issue.
The tools land on an agent run's fixed `PATH`, `/usr/local/bin`, `/usr/bin` and `/bin`.
The build leaves no apt lists and no Go module or build cache in the image.
`make update` changes only the daemon's binary, not these tools.

Tools that are neither Debian packages nor Go modules can't be named this way; they come through [a repo's own image](#a-repos-own-image).
The settings file also reaches the container through `--env-file`, where the daemon ignores both lines.

## Installing with go install

```
go install github.com/mertenvg/issuedog/cmd/issuedog@main
```

builds the daemon from `main` into `$GOBIN`, or `$HOME/go/bin` when that is unset.
A tag in place of `main`, such as `@v0.1.0`, installs that release: a tag the daemon created ([tagging.md](tagging.md)).
The binary's version is the one `go install` recorded: the tag, or for a branch a pseudo-version with the commit in it.
Outside a container `issuedog -version` prints `image none` as its second line.

A binary installed this way has no capabilities yet, so it can't run the daemon as it is; [Running on a host](#running-on-a-host) says what it needs.

## Updating a running container

`make update` updates the running daemon without rebuilding the image:

1. `docker exec issuedog go install github.com/mertenvg/issuedog/cmd/issuedog@main` builds the daemon inside the container, as the image's user, `issuedog`.
   Its `HOME` is `/work`, so the binary lands at `/work/go/bin/issuedog`, in the work volume.
2. `docker restart issuedog` starts the container again.
   The image's binary finds the file at `/work/go/bin/issuedog` and hands its capabilities over to it ([decisions](decisions.md), 132).
3. `docker exec issuedog issuedog --version` prints the updated binary's version and the image's.

`REF` names the branch, tag or commit to install, and is `main` when unset: `make update REF=v0.1.0`.
`NAME` names the daemon to update, as for `make run`: `make update NAME=other`.

The startup log then names the updated binary, its version and the image's:

```
starting issuedog v0.2.0 from /work/go/bin/issuedog, image v0.1.0
```

The updated binary must be owned by `issuedog` or root and writable by nobody else, or the daemon stops with an error that names the path and the reason; `go install` writes it that way.
It lives in the work volume, so it outlives `make run`: a rebuilt image still hands over to it until it is removed.

To go back to the image's binary, remove the file and restart the container:

```
docker exec issuedog rm /work/go/bin/issuedog
docker restart issuedog
```

With no file there, the image's binary runs on, and the startup log names `/usr/local/bin/issuedog`.

## Running on a host

The daemon can run outside a container, on a machine set up the way the `Dockerfile` sets up the image.
It needs:

- **Two users.**
  `issuedog` runs the daemon.
  `agent` runs Claude and the verify commands; its home is private to it (mode `0700`), and it is not in the `issuedog` group.
  Neither needs a login shell.
- **The binary**, owned by `root:issuedog` with mode `0750`, so that `agent` can't run it, and with the three capabilities the daemon uses to switch to `agent` for a run and to apply the firewall.
  `chown` clears file capabilities, so `setcap` comes last:

  ```
  install -o root -g issuedog -m 0750 "$(go env GOPATH)/bin/issuedog" /usr/local/bin/issuedog
  setcap cap_setuid,cap_setgid,cap_net_admin+ep /usr/local/bin/issuedog
  ```

  A process started with no-new-privileges, such as a systemd unit with `NoNewPrivileges=yes`, ignores file capabilities, so the daemon can't start that way.
- **iptables**, with `iptables-restore` and `ip6tables-restore` on the daemon's `PATH`, for the firewall around the agent's runs.
  The daemon loads its rules with them, and that replaces the whole `filter` table, so a host's own rules in it are lost: give the daemon a machine of its own.
- **git, Go, `claude`, Node and the Playwright MCP server as `mcp-server-playwright`**, each in `/usr/local/bin`, `/usr/bin` or `/bin`.
  An agent run gets only those three directories on its `PATH`, and no other environment.
  Go is the toolchain this repo's verify commands use; another repo needs its own.
- **Any extra tools the repo's verify commands or runs need**, which the image takes from `image.conf.yaml`, `local.conf.yaml` and the settings file's `IMAGE_APT_PACKAGES` and `IMAGE_GO_TOOLS` ([Extra tools in the image](#extra-tools-in-the-image)).
  A host install puts them in `/usr/local/bin`, `/usr/bin` or `/bin` itself, as root, for the same reason: a run can't install them.
- **The directories**, and the variables that place them when they differ from the image's paths:

  | Variable | The image's path | Owner and mode |
  |---|---|---|
  | `ISSUEDOG_WORK_DIR` | `/work` | `issuedog`, `0755` |
  | | its `runs` directory, `/work/runs` | `agent`, `0755` |
  | `ISSUEDOG_STATE_DIR` | `/state` | `issuedog`, `0700` |
  | `ISSUEDOG_RUN_DIR` | `/run/issuedog` | `issuedog`, `0755` |
  | `ISSUEDOG_AGENT_USER` | `agent` | |
  | `ISSUEDOG_AGENT_HOME` | `/home/agent` | `agent`, `0700` |

  The work and run directories are writable by `issuedog`, and the runs directory by `agent`.

Leave `ISSUEDOG_UPDATE_BIN` unset, so the daemon hands over to no other binary; to update it, install the new binary in its place and set the capabilities again.
`ISSUEDOG_IMAGE_VERSION` stays unset too, so the startup log and `issuedog -version` say `image none`.
The daemon's other settings are those in [What the daemon needs](#what-the-daemon-needs), and the App's key goes into the state directory with `issuedog key import < app-key.pem`, run as `issuedog`, or, [against the hub](#running-against-the-hub), the worker token with `issuedog hub import < worker-token`.

## Startup

The daemon stops with an error when a step fails:

1. It reads the settings and the App's key, or, [against the hub](#running-against-the-hub), the worker token.
2. It reads the App's name from GitHub, or the App's name, the installation and the repo from the hub, and the repo's default branch from GitHub.
3. It clones the repo, or fetches into the clone it has.
4. It reads `.issuedog/config.yaml` from the default branch, and CODEOWNERS from the base branch.
5. It checks the rules on `issuedog/*` branches.
6. It removes what a crashed run left behind.
   The same sweep of the runs dir runs before each run as well, and keeps only the checkout and HOME of the runs under way ([config.md](config.md#claudes-configuration)).
7. It starts the firewall and the egress proxy, which allows the hosts in `network.allow`.
8. It opens a relay for each entry of `network.services`: it listens on `127.0.0.1:<port>`, which a run reaches as a local service, and forwards each connection to the entry's `host:port`.
   A port it can't bind is a warning that names the entry, not a stop, and is tried again on the next pass.
   Each relay closes with the proxy when the daemon stops, and the log names each relay as it opens and closes.

Then it runs two loops until it gets SIGINT or SIGTERM:

- the conversation loop, which also runs the merge queue after each pass;
- the work loop.

A loop that found nothing to do sleeps for `loop.idle_sleep`.

While the work loop has nothing to build, it logs an info line that says it is alive and why it is idle, so a quiet log isn't mistaken for a hang:

```
work loop: idle; open nodes: 7, waiting on a person: 4, leaves blocked by an open issue: 1, parents waiting on their sub-issues: 1
```

- **open nodes** are the open issues that have a summary, so not the new ones;
- **waiting on a person** are those whose plan is neither approved nor covered by its parent's plan, those with people assigned, those waiting to be adopted, the stopped ones, and the leaves at review whose pull request waits on approval;
- **leaves blocked by an open issue** are leaves that are ready but for their blockers, or for a sub-issue in another repo that their parent's plan puts them after and whose filed issue isn't closed as completed;
- **parents waiting on their sub-issues** are parents with an open sub-issue that don't wait on a person.

A node counts under one of the last three at most; the rest of the open nodes wait on the conversation loop or the merge queue.
The line is written on the first idle pass after a pass that built, rechecked or stalled something, at once when the counts change, and otherwise at most once every five minutes, however short `loop.idle_sleep` is.
A pass that does something writes no idle line.
A change to `network.allow` or `usage_limit.pattern` takes effect on a restart; every other key is read again on each pass, `network.services` among them.
On each pass of the conversation loop the daemon opens a relay for each new entry, closes the one for each entry that is gone and keeps the rest, so a change takes effect on the next pass after it merges, with no restart.

## A shadow run

`issuedog -shadow` reads the repo and logs what the daemon would do, and writes nothing to GitHub.
It is for looking at v2's decisions on a live repo before trusting it with one.

- Only the conversation loop runs: nothing is built, pushed or merged.
- Every comment, label, assignment, sub-issue and close it would make is logged, on a line that starts with `shadow: would`.
- So is each issue it would file in another repo for a sub-issue there, as `shadow: would file in owner/name: title`, followed by the body it would file.
  Nothing is written to that repo either, and a blocked-by link to such an issue is logged the same way.
- It remembers those writes until it stops, so a conversation goes on as it would have: the daemon sees its own summary, and plans the sub-issues it “opened”.
- A conversation stops where it needs a human's answer or approval, since nobody can answer a comment that was never posted.
- Each turn is a real run of Claude, so it costs what a turn costs.
  `-issues 12,15` limits the run to those issues.
- It needs the same settings as the daemon, but not the ruleset on `issuedog/*`.
- `-config-branch name` reads `.issuedog/config.yaml` from that branch in place of the default branch.
  It is for trying a config before it is merged, and only a shadow run takes it: the daemon itself reads the default branch only.
  CODEOWNERS still comes from the base branch.

## Rate limits and outages

A REST read, a GraphQL query and the minting of an installation token that GitHub answers with 502, 503 or 504 are tried again after 1, 3 and 8 seconds.
A write and a GraphQL mutation are never sent twice: a pass that fails on one is taken again from what GitHub then shows.

Each pass lists the open issues in one request.
A thread is read again only when its issue's `updated_at` moved, or the daemon wrote to it.
Reactions don't move `updated_at`, so the daemon asks for them on every pass; GitHub answers an unchanged list without counting it against the rate limit.

## GitHub setup

1. **The App** needs these repository permissions: Contents, Issues, Pull requests and Checks read and write, and Metadata read.
   When the daemon changes files under `.github/workflows/`, it also needs Workflows read and write, or GitHub refuses its push.
   With CODEOWNERS teams it also needs the organization permission Members read.
   It needs no admin permission.
2. **CODEOWNERS** names who may approve which files.
   The App is never a code owner.
3. **A ruleset on the base branch** should:
   - require a pull request with a code owner's approval;
   - not dismiss approvals when new commits are pushed, or a clean update by the daemon would lose them ([merging.md](merging.md));
   - require the `issuedog/verify` check, with the App as its source, so nothing merges that the daemon didn't verify;
   - allow squash merges only, and block force pushes.
   The App is not on its bypass list: GitHub itself refuses a merge that lacks the approval.
4. **A ruleset on `issuedog/*`**, with the App and the repo admins on its bypass list, must restrict creations, restrict deletions and block force pushes.
   The daemon won't start without those three rules.
   So only the daemon creates and deletes its branches, and nobody rewrites them.
5. **A ruleset on `v*` tags**, with the App and the repo admins on its bypass list, should restrict creations and deletions.
   So with `tags: semver` only the daemon tags releases; [tagging.md](tagging.md) says when.
   The daemon never moves the major: an owner moves it by pushing a tag such as `v1.0.0` by hand, and the daemon counts on from there.
6. **Labels.**
   The `issuedog:*` labels need no setup: GitHub creates each one the first time the daemon adds it.

### Creating the rulesets with gh

The two branch rulesets above can be created with `gh` by someone who administers the repo.
Put the repo in place of `OWNER/REPO` and the App's ID, the `ISSUEDOG_APP_ID` of the settings, in place of `APP_ID`.
Actor `5` of type `RepositoryRole` is the repo admin role.

The ruleset on `issuedog/*`, which the daemon needs before it starts:

```bash
gh api -X POST repos/OWNER/REPO/rulesets --input - <<'EOF'
{
  "name": "issuedog branches",
  "target": "branch",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/heads/issuedog/*"], "exclude": []}},
  "rules": [{"type": "creation"}, {"type": "deletion"}, {"type": "non_fast_forward"}],
  "bypass_actors": [
    {"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"},
    {"actor_id": APP_ID, "actor_type": "Integration", "bypass_mode": "always"}
  ]
}
EOF
```

The ruleset on the base branch, here the repo's default branch:

```bash
gh api -X POST repos/OWNER/REPO/rulesets --input - <<'EOF'
{
  "name": "main",
  "target": "branch",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"], "exclude": []}},
  "rules": [
    {"type": "deletion"},
    {"type": "non_fast_forward"},
    {"type": "pull_request", "parameters": {
      "allowed_merge_methods": ["squash"],
      "dismiss_stale_reviews_on_push": false,
      "require_code_owner_review": true,
      "require_last_push_approval": false,
      "required_approving_review_count": 0,
      "required_review_thread_resolution": true
    }},
    {"type": "required_status_checks", "parameters": {
      "strict_required_status_checks_policy": false,
      "required_status_checks": [{"context": "issuedog/verify", "integration_id": APP_ID}]
    }}
  ],
  "bypass_actors": [
    {"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "pull_request"}
  ]
}
EOF
```

Its bypass entry lets a repo admin merge their own pull request, which nobody else can approve for them; leave `bypass_actors` empty to hold admins to the approval too.
For a base branch other than the default branch, name it in `include` as `refs/heads/NAME`.
If GitHub refuses the `issuedog/verify` check because the App has never posted it in that repo, create this ruleset after the daemon's first pull request.
Rulesets on a private repo need a GitHub plan that includes them.

## Cutover from v1

v1 kept an issue's state in a `stage:*` label and in markers that v2 doesn't read.
So v2 leaves alone every open issue that still carries a `stage:*` label.
To hand such an issue to v2, remove that label: v2 then reads its thread and takes a first turn on it, as on a new issue.
An issue that is no longer wanted is closed instead.

Before `v2` merges into `main`, the owner:

1. runs `make sandbox-test` and `make image-test`, which need Docker;
2. makes a shadow run on a few issues, with `make shadow ISSUES=… CONFIG_BRANCH=v2`, and reads its log.
   `main` still has v1's config, which v2 refuses, so the run takes its config from `v2`;
3. turns off “dismiss stale approvals” in the ruleset on `main`, and checks the rest of [GitHub setup](#github-setup);
4. merges `v2` into `main` with a merge commit, and builds the image from it.

The v1 daemon must stay stopped: v1 and v2 can't serve the same repo.

## Commands

| Command | What it does |
|---|---|
| `issuedog` | Runs the daemon |
| `issuedog -shadow [-issues 12,15] [-config-branch name]` | Makes a shadow run |
| `issuedog -version` | Prints the binary's own version and the image's |
| `issuedog key import [-path file]` | Stores the App's key from stdin, in `app-key.pem` in the state directory unless `-path` names another file |
| `issuedog key check [-path file]` | Checks that the stored key is usable |
| `issuedog hub import [-path file]` | Stores the hub's worker token from stdin, in `hub-token` in the state directory unless `-path` names another file |

The binary's version is the one built in with `-X main.version`, as `make image` does, or else the version `go install` recorded, or `dev` for a plain `go build`.
The image's is `ISSUEDOG_IMAGE_VERSION`, which the Dockerfile sets to the same value, or `none` outside a container:

```
$ issuedog -version
issuedog v0.0.0-20261212162007-e94173f0a1b2
image none
```
