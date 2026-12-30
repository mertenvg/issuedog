# issuedog v2

In issuedog v2, a GitHub issue is a conversation between Claude Code and the project's owners.
The work comes out of that conversation as sub-issues.
People steer in plain words in the issue thread.
Claude turns what was agreed into sub-issues, plans, code and pull requests.
Planning, building and verifying run on their own.
A human is assigned only when their attention is needed.

These files are the specification of v2 and its single source of truth.
Each file covers one area, and each sentence sits on its own line, so parallel changes rarely conflict.
`SPEC.md`, which described v1, is gone; the last commit on `main` before v2 has it.
Comments in the packages v2 kept from v1 still cite its sections as “SPEC §n”.

| File | Area |
|---|---|
| [nodes.md](nodes.md) | What a node is, its five steps and its labels |
| [roles.md](roles.md) | Who can comment, who can approve, and who gets assigned |
| [record.md](record.md) | The summary comment and the state record it holds |
| [turns.md](turns.md) | How a new event becomes a decision and an action |
| [planning.md](planning.md) | Splitting a node into sub-issues or making it a leaf |
| [work.md](work.md) | Building and verifying one leaf at a time |
| [merging.md](merging.md) | Pull requests, approval and the merge order |
| [tagging.md](tagging.md) | When and how the daemon tags the base branch with a version |
| [failures.md](failures.md) | Where failures and follow-ups go |
| [config.md](config.md) | The keys of `.issuedog/config.yaml` |
| [running.md](running.md) | What the daemon needs, how it starts, and the GitHub setup |
| [hub.md](hub.md) | What the hub needs, the GitHub App settings it depends on, how it runs, how it installs as a systemd service on Ubuntu, and how a repo is registered |
| [build-order.md](build-order.md) | The order v2 is built in, and what carries over from v1 |
| [decisions.md](decisions.md) | Judgement calls made while building, for the owner to review |

## Rules that hold everywhere

- GitHub is the only store of state.
  The daemon keeps nothing between passes that it can't rebuild from GitHub and the repo.
- Claude never changes GitHub itself.
  It returns a structured decision, and plain code checks that decision and carries it out.
- Nothing the daemon creates is left without a parent.
- Text that a human wrote is never edited by the daemon.
