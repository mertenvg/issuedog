# The hub

The hub lets a daemon serve a repo without holding the GitHub App's private key.
It holds the key itself, and mints installation tokens for the daemons it serves, each restricted to the daemon's own repo.
A repo admin signs in to the hub with GitHub, registers the repo and gets a worker token for it, which the daemon then runs on in place of the App's IDs and key; [running.md](running.md#running-against-the-hub) says how a daemon runs against the hub.

The hub is `issuedog-hub`, a second binary in this repo, and runs from its own image, built from `Dockerfile.hub`, or as a systemd service; see [Running as a systemd service](#running-as-a-systemd-service).
It keeps these in its state directory, `/state` in the image, a volume, or `/var/lib/issuedog-hub` as a service:

- `app-key.pem`, the App's private key;
- `hub.sqlite`, the store: the users who signed in, the registered repos with their installations, and the worker tokens, of which it keeps only a SHA-256 hash, the repo, who issued it and when, and when it was revoked;
- `autocert`, with `ISSUEDOG_HUB_TLS=letsencrypt` alone, the certificate from Let's Encrypt and its account's key; see [Serving HTTPS](#serving-https).

It holds no user's GitHub token: a user's is used during the sign-in alone, to read who they are.

## What the hub needs

The hub reads its settings from the environment.
`make hub-run` passes them from one settings file, `hub.env`, one `NAME=value` per line with no quotes, which git and the images' build context leave out.

| Setting | Meaning | Default |
|---|---|---|
| `ISSUEDOG_HUB_APP_ID` | The App's ID, a positive number, as the App's settings page shows it | Required |
| `ISSUEDOG_HUB_CLIENT_ID` | The App's client ID, from the same page, which is not its App ID | Required |
| `ISSUEDOG_HUB_CLIENT_SECRET` | A client secret generated for the App; see [The GitHub App's settings](#the-github-apps-settings) | Required |
| `ISSUEDOG_HUB_URL` | The hub's public base URL, as users' browsers reach it: an `http` or `https` URL with no query or fragment, such as `https://hub.example.com`; a trailing slash is dropped | Required |
| `ISSUEDOG_HUB_LISTEN` | The address the hub listens on, as `host:port` with a port number, such as `127.0.0.1:8080` | `:8080`, or `:443` with TLS on |
| `ISSUEDOG_HUB_TLS` | `letsencrypt` to serve HTTPS with a certificate from Let's Encrypt, or `off`; see [Serving HTTPS](#serving-https). With it on, `ISSUEDOG_HUB_URL` must be an `https` URL whose host is a DNS name, not an IP address or `localhost`, with no port or port 443 | `off` |
| `ISSUEDOG_HUB_TLS_EMAIL` | The contact address the hub gives Let's Encrypt for its account, with TLS on, which Let's Encrypt may write to about the certificate | None |
| `ISSUEDOG_HUB_STORE` | The store's SQLite file, as an absolute path | `hub.sqlite` in the state directory |
| `ISSUEDOG_HUB_STATE_DIR` | The state directory, as an absolute path | `/state` |
| `app-key.pem` in the state directory | The App's private key, stored once with `issuedog-hub key import < app-key.pem` | Required |

The client ID and the client secret are each one word, with no spaces or quotes; a value in quotes is refused, since Docker's `--env-file` keeps them.
A missing or malformed setting stops the hub at startup with an error that names the setting and says what it must be.
The hub reads the key with the daemon's checks: a regular file owned by the hub's own user, with no access for group or others, or it stops with an error naming the file.

### Serving HTTPS

With `ISSUEDOG_HUB_TLS=letsencrypt`, the hub serves HTTPS itself, with a certificate it gets and renews from Let's Encrypt for the host of `ISSUEDOG_HUB_URL`, and refuses a connection for any other name.
That needs the URL's name to resolve to the host, and ports 80 and 443 of the host to be reachable from the internet.
The hub listens on port 80 too, on the host of `ISSUEDOG_HUB_LISTEN`: it answers Let's Encrypt's check of the name there, and redirects every other request to `ISSUEDOG_HUB_URL` with the request's path.
The hub keeps the certificate and its Let's Encrypt account's key in `autocert` in the state directory, with mode 0700.
Turning it on accepts [Let's Encrypt's terms of service](https://letsencrypt.org/repository/) for the hub's account.

Otherwise the hub serves plain HTTP, and goes behind a proxy that serves HTTPS on `ISSUEDOG_HUB_URL`.
Either way the URL should be `https`: the sign-in's cookies are marked `Secure` when it is, and the worker tokens and the installation tokens cross the connection.

## The GitHub App's settings

The hub runs on the App the daemons use, with the repository permissions [running.md](running.md#github-setup) lists; its own checks need nothing beyond them.
On the App's settings page:

1. **Callback URL**, under Identifying and authorizing users: `ISSUEDOG_HUB_URL` followed by `/oauth/callback`, such as `https://hub.example.com/oauth/callback`.
   GitHub sends a user back there after the sign-in, and refuses a sign-in whose callback the App doesn't list.
   The hub logs the callback URL it uses as it starts.
2. **Client secrets**: generate one, and copy it into `ISSUEDOG_HUB_CLIENT_SECRET` at once, since GitHub shows it only then.
   The hub sends it to GitHub, with the client ID, to exchange a sign-in's code for the user's token.
   To rotate it, generate a second one, set it, run `make hub-run` again, then delete the first.
3. **Request user authorization (OAuth) during installation**: off.
   A sign-in starts at the hub's own sign-in link, which sets the state the callback checks; GitHub sending an installer to the callback straight from an installation would be refused for a state that doesn't match.
4. **User authorization**, which the sign-in is: GitHub's web flow for the App, the one every App has.
   Each user authorizes the App once, on their first sign-in.
   The hub uses the user's token to read `GET /user`, who they are, and for nothing else, so the App needs no account permission for it.
   Neither Device Flow nor the expiry of user tokens matters to the hub.
5. **Where can this GitHub App be installed?**: Any account, so that admins of repos in other accounts can install it on their repos.
   With Only on this account, only the App owner's repos can be registered.

## Running the hub

The `Makefile` has a recipe for each step. They need Docker.

1. Write the settings above to `hub.env` in a checkout of issuedog.
   `HUB_ENV_FILE=path` names another file.
2. `make hub-image` builds the image as `issuedog-hub`.
3. Store the App's key in the state volume, once, then delete the downloaded file:
   `docker run --rm -i -v issuedog-hub-state:/state issuedog-hub key import < app-key.pem`
4. `make hub-run` builds the image and starts the hub in the background, as the container `issuedog-hub`, publishing the port of `ISSUEDOG_HUB_LISTEN`, 8080 by default, on the same port of the host.
   `HUB_PORT=80` publishes it on another.
   Docker starts it again when it stops with an error.
   A hub that is running already is stopped and replaced.
5. `make hub-logs` follows its log, and writes it to `logs/hub.out` too; `make hub-stop` stops it.

`HUB_NAME` names the container and its volume, `$HUB_NAME-state`, and is `issuedog-hub` when unset; `HUB_IMAGE` names the image.
The image runs the hub as the user `issuedog`, uid 10001, as the daemon's image does, and nothing in it runs as root.

Without a checkout, each release's image is published to `ghcr.io/mertenvg/issuedog-hub`, tagged with the release and as `latest`:

```
docker run --rm -i -v issuedog-hub-state:/state ghcr.io/mertenvg/issuedog-hub:<tag> key import < app-key.pem
docker run -d --name issuedog-hub --restart unless-stopped --env-file hub.env \
  -v issuedog-hub-state:/state -p 8080:8080 ghcr.io/mertenvg/issuedog-hub:<tag>
```

Without Docker or Go, each release has the hub's binary for linux/amd64 and linux/arm64 among its assets, on [the releases page](https://github.com/mertenvg/issuedog/releases); [Running as a systemd service](#running-as-a-systemd-service) installs it on an Ubuntu VPS.
From source,

```
go install github.com/mertenvg/issuedog/cmd/issuedog-hub@main
```

builds the hub into `$GOBIN`, or `$HOME/go/bin` when that is unset.
Either way, to run it by hand, set `ISSUEDOG_HUB_STATE_DIR` to a directory of the hub's own, with mode 0700, store the key there with `issuedog-hub key import < app-key.pem`, set the other settings, and run `issuedog-hub`.

The hub stops on SIGINT or SIGTERM, letting the requests in flight finish for up to ten seconds.
A sign-in lasts eight hours, and a restart signs everyone out, since the key that seals the sign-in's cookie is drawn anew at each start; the worker tokens and the registrations are in the store and outlive it.
The hub remembers the installation token it last handed out for each worker token in memory only, so a worker token revoked after a restart leaves that installation token to expire as GitHub set it, within the hour.

## Running as a systemd service

These steps take a fresh Ubuntu VPS to the hub running as a systemd service, serving HTTPS on its own name with a certificate from Let's Encrypt, from a release's binary and the unit in [deploy/systemd/issuedog-hub.service](../deploy/systemd/issuedog-hub.service).
The unit runs `/usr/local/bin/issuedog-hub` as the system user `issuedog-hub`, reads its settings from `/etc/issuedog-hub/hub.env`, and sets `ISSUEDOG_HUB_STATE_DIR` to `/var/lib/issuedog-hub`, which holds the App's key, the store and the certificate cache.
It lets the hub bind ports 80 and 443, starts it again 5 seconds after it fails, and gives it 20 seconds to stop.
Run the steps as root, in a shell from `sudo -i`, in a directory of your own for the downloads.

1. Create the hub's user, with no login shell and the state directory as its home:

   ```
   useradd --system --user-group --home-dir /var/lib/issuedog-hub --no-create-home --shell /usr/sbin/nologin issuedog-hub
   ```

2. Download the release's archive for the VPS's architecture, `amd64` or `arm64`, and the release's checksums file, and check the archive against it:

   ```
   TAG=<tag>
   ARCH=$(dpkg --print-architecture)
   curl -fsSLO "https://github.com/mertenvg/issuedog/releases/download/${TAG}/issuedog-hub_${TAG}_linux_${ARCH}.tar.gz"
   curl -fsSLO "https://github.com/mertenvg/issuedog/releases/download/${TAG}/issuedog-hub_${TAG}_checksums.txt"
   sha256sum -c --ignore-missing "issuedog-hub_${TAG}_checksums.txt"
   ```

   `sha256sum` prints `OK` for the archive, and stops with an error when it doesn't match; `--ignore-missing` skips the other architecture's archive, which the file lists too.

3. Unpack the binary and install it:

   ```
   tar -xzf "issuedog-hub_${TAG}_linux_${ARCH}.tar.gz" issuedog-hub
   install -m 0755 issuedog-hub /usr/local/bin/issuedog-hub
   issuedog-hub -version
   ```

4. Point a DNS name at the VPS, such as `hub.example.com`, with an A record for its IPv4 address and an AAAA record for its IPv6 address if it has one, and wait until `getent hosts hub.example.com` prints them.
   Open ports 80 and 443 in the firewall, allowing SSH before the firewall is enabled:

   ```
   ufw allow OpenSSH
   ufw allow 80,443/tcp
   ufw enable
   ```

   A firewall the VPS's provider keeps in front of it must let ports 80 and 443 in too.

5. Write the settings to `/etc/issuedog-hub/hub.env`, with mode 0600, since it holds the client secret:

   ```
   install -d -m 0755 /etc/issuedog-hub
   install -m 0600 /dev/null /etc/issuedog-hub/hub.env
   nano /etc/issuedog-hub/hub.env
   ```

   with the settings from [What the hub needs](#what-the-hub-needs), one `NAME=value` per line with no quotes:

   ```
   ISSUEDOG_HUB_APP_ID=<the App's ID>
   ISSUEDOG_HUB_CLIENT_ID=<the App's client ID>
   ISSUEDOG_HUB_CLIENT_SECRET=<the App's client secret>
   ISSUEDOG_HUB_URL=https://hub.example.com
   ISSUEDOG_HUB_TLS=letsencrypt
   ISSUEDOG_HUB_TLS_EMAIL=<an address for Let's Encrypt, or leave this line out>
   ```

   `ISSUEDOG_HUB_URL` is `https` on the name of step 4, with no port, and the App's callback URL is that URL followed by `/oauth/callback`; see [The GitHub App's settings](#the-github-apps-settings).
   Leave `ISSUEDOG_HUB_LISTEN` out, so the hub serves HTTPS on `:443` and the challenge on `:80`, and leave `ISSUEDOG_HUB_STATE_DIR` out too, since a value in `hub.env` would replace the unit's `/var/lib/issuedog-hub`.

6. Create the state directory, owned by the hub's user with mode 0700, copy the App's key to the VPS, such as with `scp`, import it into the state directory as the hub's user, and delete the copy:

   ```
   install -d -o issuedog-hub -g issuedog-hub -m 0700 /var/lib/issuedog-hub
   sudo -u issuedog-hub ISSUEDOG_HUB_STATE_DIR=/var/lib/issuedog-hub /usr/local/bin/issuedog-hub key import < app-key.pem
   rm app-key.pem
   ```

   Importing it as `issuedog-hub` makes that user the key's owner, which the hub checks as it starts.

7. Install the unit from `deploy/systemd/` and have systemd read it:

   ```
   curl -fsSLO "https://raw.githubusercontent.com/mertenvg/issuedog/${TAG}/deploy/systemd/issuedog-hub.service"
   cp issuedog-hub.service /etc/systemd/system/
   systemctl daemon-reload
   ```

8. Enable the service, so it starts at each boot, and start it now:

   ```
   systemctl enable --now issuedog-hub
   ```

9. Read its log:

   ```
   journalctl -u issuedog-hub -f
   ```

   The hub logs `hub listening on https://[::]:443, and on http://[::]:80 for Let's Encrypt's challenge`, with the callback URL it uses.
   It gets the certificate at the first HTTPS request for its name, so open `ISSUEDOG_HUB_URL` in a browser; a failure to get it is in the log.
   `systemctl status issuedog-hub` says whether it is running.

To update the hub, download and check the next release's archive as in step 2, with `TAG` set to its tag, then install its binary over the old one and restart the service:

```
tar -xzf "issuedog-hub_${TAG}_linux_${ARCH}.tar.gz" issuedog-hub
install -m 0755 issuedog-hub /usr/local/bin/issuedog-hub
systemctl restart issuedog-hub
```

The key, the store and the certificate stay in `/var/lib/issuedog-hub`, and the restart signs everyone out, as any restart does.
When the release changes the unit, install it again as in step 7 before the restart.

The alternative to the hub's own HTTPS is to leave `ISSUEDOG_HUB_TLS` unset, so the hub serves plain HTTP on `ISSUEDOG_HUB_LISTEN`, `:8080` by default, behind a reverse proxy that serves HTTPS on `ISSUEDOG_HUB_URL`.

## Registering a repo

A repo's admin, on GitHub's side and then on the hub's:

1. Installs the App on the repo, from the App's public page, `https://github.com/apps/<slug>`, choosing the repo under Only select repositories, or All repositories.
2. Opens `ISSUEDOG_HUB_URL` and signs in with GitHub, authorizing the App the first time.
3. Enters the repo as `owner/name` and registers it.
   The hub refuses the repo, saying why, when the App isn't installed on it or the user isn't an admin of it; it reads the installation with the App's key, and the user's role with an installation token restricted to the repo, which it revokes after.
4. Copies the worker token the next page shows.
   The hub keeps only its hash and shows it once.
   The daemon takes it as `ISSUEDOG_HUB_TOKEN`, or from `hub-token` in its state volume; see [Running against the hub](running.md#running-against-the-hub).

The hub's home page lists the user's worker tokens by repo, with when each was issued and whether it is live, and never shows a token again.
Registering a repo again issues another worker token, and the first stays live until it is revoked.
Revoke revokes a token: from then on the hub answers its worker with 401, so the daemon stops at its next request to the hub, and the hub revokes on GitHub the installation token it last handed out for it.

## Commands

| Command | What it does |
|---|---|
| `issuedog-hub` | Serves the hub, with the settings in the environment |
| `issuedog-hub -version` | Prints the binary's version |
| `issuedog-hub key import [-path file]` | Stores the App's key from stdin with mode 0600, in `app-key.pem` in the state directory unless `-path` names another file, as `issuedog key import` does |

The version is the one built in with `-X main.version`, as `make hub-image` and the published image do, or else the version `go install` recorded, or `dev` for a plain `go build`.
