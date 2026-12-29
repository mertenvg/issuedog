# issuedog

issuedog works through a repo's GitHub issues with Claude Code.
Every issue is a conversation: people say what they want in plain words, and Claude asks, plans, splits the work into sub-issues, builds each one, verifies it, and opens a pull request for a human to approve.

- An issue is split until each part is small enough to verify and release by itself.
- Each such part becomes one short pull request into the base branch.
- Only owners and code owners approve; the daemon merges approved pull requests in a safe order.
- GitHub is the only store of state: every decision is in the issue's thread.

The specification is in [docs](docs/README.md), one file per area.
[docs/running.md](docs/running.md) says what the daemon needs and how to set a repo up.
[docs/hub.md](docs/hub.md) says how to run the hub, which holds the App's key for daemons that run without it, and how a repo is registered with it.

```sh
make vet lint test   # the checks every change must pass
make image-test      # the same tests in the sandbox image, as the agent user
```
