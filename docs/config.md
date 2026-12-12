# Configuration

The daemon reads `.issuedog/config.yaml` from the default branch of the target repo, never from a working branch.
A change to it takes effect on the next pass after it merges, except `network.allow` and `usage_limit.pattern`, which are read at startup.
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
usage_limit:
  pattern: "(?i)usage limit"
app:
  start: npm run dev
  url: http://127.0.0.1:3000
  ready_timeout: 2m
repos: [mertenvg/site]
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
| `usage_limit.pattern` | The pattern that marks a run's failure as a usage limit | As in v1 |
| `app.start` | The shell command that starts the repo's app in a checkout; required in an `app` section | None |
| `app.url` | Where the app answers once it is up: an `http` or `https` URL on `127.0.0.1`, `localhost` or `::1`; required in an `app` section | None |
| `app.ready_timeout` | How long the app may take to answer at `app.url` | `2m` |
| `repos` | Other repos, as `owner/name`, a plan may file sub-issues into | None |

The `app` section is optional.
A repo without it has no app and is verified as before.
A `url` on any other host is an error that names `app.url`, as a missing `start` or `url` names its key.

Each entry in `repos` is exactly `owner/name`, with one slash, both sides non-empty and no spaces.
An entry that isn't, an entry listed twice, or the daemon's own repo, as `ISSUEDOG_REPO` gives it, is an error that names `repos`.
Case doesn't count in either comparison, as GitHub ignores it in repo names.
Nothing reads the list yet.

There are three kinds of run:

- `converse` is a turn of the conversation loop, including planning and a parent's outcome check;
- `build` is the implementer;
- `verify` is the verifier.

An unknown key is an error that names it, so a typo never silently changes nothing.
A v1 config is refused the same way, by its first v1 key.

The prompts and the schemas of the three kinds of run are part of the daemon, not of the target repo.
