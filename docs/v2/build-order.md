# Build order

v2 is built on the `v2` branch, by hand, one leaf at a time.
Each leaf is a pull request into `v2` that leaves the branch building and its tests passing.
`v2` merges into main at cutover, and main keeps v1 until then.

## What carries over from v1

| Part | v2 | Why |
|---|---|---|
| GitHub client and App auth (`internal/github`, `internal/appkey`) | Keep | Proven against the real API and its rate limits |
| Repo and merge operations (`internal/repo`) | Keep | Merge checks and conflict detection already work |
| Agent runner and usage gate (`internal/agent`) | Keep | Runs Claude Code and backs off on usage limits |
| Sandbox, firewall and egress proxy | Keep | The isolation of a run doesn't change |
| Verify commands (`internal/verify`) | Keep the commands; drop the tip checks | Commands run on every leaf; with no parent branches there are no tips to check |
| Failure filing | Keep, re-parented | Failures become sub-issues of their cause |
| Command parser (`/approve`, `/revise`…) | Replace | The interpreter's structured decisions take over |
| Stage labels and state machine (`internal/state`) | Replace | A small state record per node; the thread steers |
| Fixed epic → story → task levels | Replace | Nodes nest as deep as the work needs |
| The v1 daemon (`internal/daemon`) | Replace | It is the orchestration layer v2 rebuilds |
| `SPEC.md` as one large file | Replace | One file per area, one sentence per line |

The v1 daemon stays in the tree until the v2 daemon is wired into the binary.
That way every leaf leaves a binary that still works, and v1's code is there to read while its replacement is written.
The leaf that wires v2 in also removes v1's daemon, state machine and `SPEC.md`.

## Leaves

1. **The spec.**
   These files.
2. **The node model.**
   The state record, the summary comment, and reading a node and its new events from a GitHub snapshot.
3. **Roles and authority.**
   Owners, codeowners and collaborators; who may be behind which decision.
4. **The interpreter.**
   The decision schema, the prompt, and the code that validates a decision.
5. **The replay harness.**
   Replays recorded v1 threads through the interpreter and compares its decisions with what happened.
   The bar: no hedge or refusal is read as approval, and every ambiguous case produces a question.
6. **The conversation loop.**
   Turns, authority checks, summary updates, and carrying out a split.
7. **The work loop.**
   Building and verifying one leaf at a time, and opening its pull request.
8. **The merge queue.**
   Approval checks, the merge order, and updates after each merge.
9. **Failures and follow-ups.**
   A broken base branch, a parent's missing outcome, and follow-up sub-issues.
   This leaf had nothing left to build: leaf 6 does the outcome check, leaf 7 files follow-ups, and leaf 8's merge rule made the broken-base handling unnecessary ([decisions.md](decisions.md), 46 and 51).
10. **Wiring.**
    The binary runs the v2 loops, and v1's orchestration is removed.
11. **Shadow run.**
    v2 reads the live repo and logs its decisions without acting.
    The owner reviews them before cutover.
12. **Cutover.**
    `v2` merges into main.
    The steps are in [running.md](running.md), Cutover from v1; the merge is the owner's.

A later leaf may be split further when it turns out to hold more than one releasable part.
