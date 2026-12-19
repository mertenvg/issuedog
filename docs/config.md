# Configuration

The daemon reads `.issuedog/config.yaml` from the default branch of the target repo, never from a working branch, and never reads `.issuedog/config.local.yaml`, which only the image build reads ([running.md](running.md#extra-tools-in-the-image)).
A change to it takes effect on the next pass after it merges, except `network.allow` and `usage_limit.pattern`, which are read at startup; every other key, `network.services` included, is read again on each pass.
A repo without the file isn't served: the daemon stops at startup and says so.

```yaml
base_branch: main
verify:
  commands:
    - go vet ./...
    - go test ./...
  command_timeout: 20m
runs:
  model: { converse: fable, build: opus, verify: fable }
  effort: { build: high, verify: medium }
  timeouts: { converse: 20m, build: 60m, verify: 30m }
  max_turns: { converse: 60, build: 200, verify: 80 }
loop:
  idle_sleep: 60s
  max_attempts: 5
network:
  allow: [api.anthropic.com]
  services: [db:5432]
usage_limit:
  pattern: "(?i)usage limit"
app:
  start: npm run dev
  url: http://127.0.0.1:3000
  ready_timeout: 2m
attention:
  - why: the daemon's own config changes
    paths: [.issuedog/config.yaml]
  - why: the merge rules decide what ships
    paths: [/internal/mergequeue/, "*.sql"]
repos: [mertenvg/site]
tags: semver
image:
  apt_packages: [postgresql-client]
  go_tools: [google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6]
```

| Key | Meaning | Default |
|---|---|---|
| `base_branch` | The branch pull requests go into, and the one CODEOWNERS is read from | The repo's default branch |
| `verify.commands` | Commands that must pass on a leaf's branch, again after each update of it | None |
| `verify.command_timeout` | The time one command may take | `20m` |
| `runs.model`, `runs.effort` | The model and effort of each kind of run | Claude Code's own defaults |
| `runs.timeouts`, `runs.max_turns` | The bounds of each kind of run | As in the example |
| `loop.idle_sleep` | How long a loop sleeps when it found nothing to do | `60s` |
| `loop.max_attempts` | Build passes per revision, and failed runs in a row, before a human is assigned | `5` |
| `network.allow` | Hosts a sandboxed run may reach | `api.anthropic.com` |
| `network.services` | Services the daemon relays to a run, each as `host:port`: the daemon listens on `127.0.0.1:<port>` and forwards each connection to `host:port` on its network | None |
| `usage_limit.pattern` | The pattern that marks a run's failure as a usage limit | As in v1 |
| `app.start` | The shell command that starts the repo's app in a checkout; required in an `app` section | None |
| `app.url` | Where the app answers once it is up: an `http` or `https` URL on `127.0.0.1`, `localhost` or `::1`; required in an `app` section | None |
| `app.ready_timeout` | How long the app may take to answer at `app.url` | `2m` |
| `attention` | Rules that name the paths whose changes deserve a closer look, each with a one-line `why` and one or more CODEOWNERS-style `paths` | One rule for `.issuedog/config.yaml` |
| `repos` | Other repos, as `owner/name`, a plan may file sub-issues into | None |
| `tags` | How the daemon tags the base branch when a root completes; `semver` is the one value | None |
| `image.apt_packages` | Debian packages the image build installs, each a name with an optional `=version` | None |
| `image.go_tools` | Go tools the image build installs into `/usr/local/bin`, each as `module@version` | None |

The `app` section is optional.
A repo without it has no app and is verified as before.
A `url` on any other host is an error that names `app.url`, as a missing `start` or `url` names its key.

The `attention` section is a list of rules.
By default it has one, `why: the daemon's own config changes` with the path `.issuedog/config.yaml`.
A repo's own list replaces the default, as every list in the config does, so a repo that wants to keep it lists it again; `attention: []` turns attention off.
Each rule needs a `why` of one line and at least one path; a rule without either, a `why` of more than one line or a path that is no pattern is an error that names the rule by its position, as `attention[1]`.
A path is a pattern as in CODEOWNERS and matches as it does there: `docs/` matches every file under any `docs` directory, `*.md` every Markdown file, `/internal/config/**` every file under `internal/config` at the root and `.issuedog/config.yaml` that one file.
A changed file can match more than one rule; it then has the `why` of each, each once.

Each entry in `network.services` is `host:port`, such as `db:5432`, split on its last colon: a host that is a name on the daemon's network or an IPv4 address, and a port.
For each, the daemon listens on `127.0.0.1:<port>` as its own user, which the firewall doesn't filter, so a run connects to `127.0.0.1:<port>` as to a local service, through no proxy.
Each connection is forwarded to `host:port`, with the host resolved and dialed when the connection comes, so a service that starts or restarts after the daemon is reached with no restart; a connection that can't be forwarded is closed, and a warning names the entry.
The list is read on each pass like every key but `network.allow` and `usage_limit.pattern`: the daemon opens a relay for each new entry, closes the listener of each entry that is gone, whose open connections run on until either side closes, and keeps the rest.
An entry that isn't `host:port`, a host that is empty or has a space, slash or colon, a port that isn't a number in 1–65535, or two entries with one port is an error that names `network.services`.
A port the daemon can't bind, such as the egress proxy's `3128` or one another process holds, is a warning that names the entry, and is tried again on the next pass.
The key has no default: a config without it relays nothing.

Each entry in `repos` is exactly `owner/name`, with one slash, both sides non-empty and no spaces.
An entry that isn't, an entry listed twice, or the daemon's own repo, as `ISSUEDOG_REPO` gives it, is an error that names `repos`.
Case doesn't count in either comparison, as GitHub ignores it in repo names.
Nothing reads the list yet.

`tags` has one value, `semver`: the daemon tags the base branch's tip with a semantic version when a root completes.
A repo without the key is tagged never.
Any other value is an error that names `tags`.
Nothing reads the key yet.

The `image` section names the extra tools the repo's verify commands and runs need, which the image build installs ([running.md](running.md#extra-tools-in-the-image)).
The daemon parses and validates it as every other key, but acts on nothing in it: the tools are installed when the image is built, from the `.issuedog/config.yaml` of the checkout the image is built from, so a change takes effect when the image is built again.
An entry that is empty or holds whitespace, or a Go tool that isn't `module@version`, is an error that names the key and the entry.

There are three kinds of run:

- `converse` is a turn of the conversation loop, including planning and a parent's outcome check;
- `build` is the implementer;
- `verify` is the verifier.

An unknown key is an error that names it, so a typo never silently changes nothing.
A v1 config is refused the same way, by its first v1 key.

The prompts and the schemas of the three kinds of run are part of the daemon, not of the target repo.

## Claude's configuration

Claude's configuration in a repo is every `CLAUDE.md` and `CLAUDE.local.md`, every `.claude/` directory, and `.mcp.json` at the root.
Claude Code reads it from a run's working tree, so which version a run gets depends on the kind of run:

- a `converse` run reads the base branch's, from its checkout of the base branch's tip;
- a `build` run reads the leaf's branch's, which is its own work;
- a `verify` run reads the base branch's: its working tree holds the base branch's version of those paths, whatever the branch holds, while the change it judges is still `git diff <base>...HEAD`, which shows what the branch does to them.

Every Claude run starts with an empty HOME, made for it and removed after it.
Before each run, the runs dir is swept of anything but the checkout and HOME of the runs under way.
So nothing a run leaves outside its checkout, such as a `CLAUDE.md` in a parent directory or a file under `~/.claude`, reaches another.

A change to Claude's configuration goes through a pull request as any change does, and the pull request's body lists the configuration files it changes ([merging.md](merging.md#the-pull-request)).
A repo names those paths in CODEOWNERS to limit who may approve a change to them, as for any path, since the daemon matches an approval against the files a pull request changes.
