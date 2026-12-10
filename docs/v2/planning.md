# Planning

Planning a node does one of two things.
If the work holds more than one releasable part, the plan splits it into sub-issues, one per part.
If the work is already the smallest part that can be verified and released on its own without degrading the product, the node becomes a leaf.

## The plan of a parent

- The plan lists the sub-issues in the order they should merge.
- Each sub-issue has a title, an outcome, a done-when list and the paths it expects to touch.
- A sub-issue that needs another one merged first names it.
  The daemon records that as a blocked-by link on GitHub.
- Every sub-issue must leave the base branch releasable when it merges on its own, given the ones it names are merged.
- The plan says how the parent's own outcome will be checked once all sub-issues are merged.

## The plan of a leaf

- The plan gives the approach in a few sentences and the paths it expects to touch.
- The done-when list names the checks the verifier will make, beyond the verify commands.
- The plan names the pull request's title, which starts with `feat:`, `fix:` or `chore:`.

## Carrying out an approved split

1. The daemon creates each sub-issue with a body written by Claude: the outcome, the done-when list and a link to the parent.
2. It links each one to the parent as a sub-issue, and adds the blocked-by links.
3. It writes the sub-issues' numbers into the parent's summary and moves the parent to Build.

Each sub-issue then starts at Discuss with its own summary comment.
Its first turn usually goes straight to a plan, because the parent's plan already says what it is for.
The body ends with a hidden marker, `<!-- issuedog:child scope=parent -->`, which tells the sub-issue's first turn how it starts.
A sub-issue's record starts with `scope=parent`, so its plan needs no approval of its own unless [turns.md](turns.md) says it does.

If the daemon stops halfway through a split, the next pass finds the sub-issues already created by their title and parent, and creates only the missing ones.

## Changing a plan later

- A revision to a parent's plan may add, change or drop sub-issues.
  It needs approval again, as a change of scope.
- A dropped sub-issue that isn't closed yet is closed as not planned, with a note that names the revision.
- A sub-issue that is already merged is never undone by a revision.
  Undoing it is new work, planned as a new sub-issue.
- A revision to a leaf that is being built waits until the build pass ends.

## Sub-issues a human adds

A human may add a sub-issue to a node by hand.
If its author is an owner or a codeowner, it starts like any node, with `scope=own`.
Otherwise it waits for adoption, as [nodes.md](nodes.md) describes.
The parent's summary lists it on the parent's next turn.
