# Configuration

The daemon reads `.issuedog/config.yaml` from the base branch of the target repo, never from a working branch.
A change to it takes effect on the next pass after it merges.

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
```

| Key | Meaning | Default |
|---|---|---|
| `base_branch` | The branch pull requests go into, and the one the config, CODEOWNERS and prompts are read from | The repo's default branch |
| `verify.commands` | Commands that must pass on a leaf's branch and on the base branch after a merge | None |
| `verify.command_timeout` | The time one command may take | `20m` |
| `runs.model`, `runs.effort` | The model and effort of each kind of run | Claude Code's own defaults |
| `runs.timeouts`, `runs.max_turns` | The bounds of each kind of run | As in the example |
| `loop.idle_sleep` | How long a loop sleeps when it found nothing to do | `60s` |
| `loop.max_attempts` | Build passes per revision, and failed runs in a row, before a human is assigned | `5` |
| `network.allow` | Hosts a sandboxed run may reach | `api.anthropic.com` |
| `usage_limit.pattern` | The pattern that marks a run's failure as a usage limit | As in v1 |

There are three kinds of run:

- `converse` is a turn of the conversation loop, including planning and a parent's outcome check;
- `build` is the implementer;
- `verify` is the verifier.

An unknown key is an error that names it, so a typo never silently changes nothing.
