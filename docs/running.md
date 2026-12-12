# Running the daemon

One daemon serves one repo.
It runs in the image the `Dockerfile` builds, as the `issuedog` user, and runs Claude and the verify commands as the `agent` user, behind a firewall and an egress proxy.

## What the daemon needs

| Setting | Meaning |
|---|---|
| `ISSUEDOG_REPO` | The repo, as `owner/name` |
| `ISSUEDOG_APP_ID`, `ISSUEDOG_INSTALLATION_ID` | The GitHub App and its installation on the repo's owner |
| `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY` | Claude's credential; exactly one |
| `ISSUEDOG_WORK_DIR` | Where the clone and the runs go; `/work` when unset |
| `ISSUEDOG_STATE_DIR` | Where the App's key, the lease and the run results go; `/state` when unset |
| `ISSUEDOG_RUN_DIR` | Where each run's context files go; `/run/issuedog` when unset |
| `ISSUEDOG_AGENT_USER` | The user Claude and the verify commands run as; `agent` when unset |
| `ISSUEDOG_AGENT_HOME` | That user's home; `/home/agent` when unset |
| `app-key.pem` in the state directory | The App's private key, stored once with `issuedog key import < app-key.pem` |

The image sets none of the five directory and user variables, so it uses the defaults; a host install sets them to place things elsewhere.
The key and the token are never written to a checkout and never reach a run's environment, except Claude's credential, which a run of Claude needs.

## Running the image

The `Makefile` has a recipe for each step. They need Docker.

1. Write the settings above to `.env` in the checkout, one `NAME=value` per line with no quotes.
   Git and the image's build context both leave that file out.
   `ENV_FILE=path` names another file.
2. Store the App's key in the state volume, once, then delete the downloaded file:
   `docker run --rm -i --cap-add NET_ADMIN -v issuedog-state:/state issuedog key import < app-key.pem`
3. `make image` builds the image as `issuedog`.
4. `make shadow ISSUES=12,15` builds it and makes a [shadow run](#a-shadow-run) in the foreground.
   Without `ISSUES` it takes every open issue.
   `CONFIG_BRANCH=name` takes the config from that branch.
5. `make run` builds it and starts the daemon in the background, as the container `issuedog`.
   Docker starts it again when it stops with an error.
   A daemon that is running already is stopped and replaced.
   `make logs` follows it, and writes what it logs to `logs/live.out` too; `make stop` stops it.

The daemon keeps its clone and its runs in the volume `issuedog-work`.
A shadow run has its own, `issuedog-shadow-work`, so it can run beside the daemon.
Both read the key from `issuedog-state`.

`NAME` names the daemon, and is `issuedog` when unset.
The container is `$NAME` and the shadow run's `$NAME-shadow`, and the volumes are `$NAME-state`, `$NAME-work` and `$NAME-shadow-work`.
For any other name the settings file is `$NAME.env` and `make logs` writes to `logs/live-$NAME.out`; `ENV_FILE=path` still names another settings file.
`make run`, `make shadow`, `make logs` and `make stop` each take it: `make run NAME=other`.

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

## Startup

The daemon stops with an error when a step fails:

1. It reads the settings and the App's key.
2. It reads the App's name and the repo's default branch from GitHub.
3. It clones the repo, or fetches into the clone it has.
4. It reads `.issuedog/config.yaml` from the default branch, and CODEOWNERS from the base branch.
5. It checks the rules on `issuedog/*` branches.
6. It removes what a crashed run left behind.
   The same sweep of the runs dir runs before each run as well, and keeps only the checkout and HOME of the runs under way ([config.md](config.md#claudes-configuration)).
7. It starts the firewall and the egress proxy, which allows the hosts in `network.allow`.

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
- **leaves blocked by an open issue** are leaves that are ready but for their blockers;
- **parents waiting on their sub-issues** are parents with an open sub-issue that don't wait on a person.

A node counts under one of the last three at most; the rest of the open nodes wait on the conversation loop or the merge queue.
The line is written on the first idle pass after a pass that built, rechecked or stalled something, at once when the counts change, and otherwise at most once every five minutes, however short `loop.idle_sleep` is.
A pass that does something writes no idle line.
A change to `network.allow` or `usage_limit.pattern` takes effect on a restart; every other key is read again on each pass.

## A shadow run

`issuedog -shadow` reads the repo and logs what the daemon would do, and writes nothing to GitHub.
It is for looking at v2's decisions on a live repo before trusting it with one.

- Only the conversation loop runs: nothing is built, pushed or merged.
- Every comment, label, assignment, sub-issue and close it would make is logged, on a line that starts with `shadow: would`.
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
5. **Labels.**
   The `node:*` labels need no setup: GitHub creates each one the first time the daemon adds it.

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

The binary's version is the one built in with `-X main.version`, as `make image` does, or else the version `go install` recorded, or `dev` for a plain `go build`.
The image's is `ISSUEDOG_IMAGE_VERSION`, which the Dockerfile sets to the same value, or `none` outside a container:

```
$ issuedog -version
issuedog v0.0.0-20261212162007-e94173f0a1b2
image none
```
