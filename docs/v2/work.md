# The work loop

The work loop builds and verifies one leaf at a time.
When no leaf is ready, it waits.

## Which leaf is next

A leaf is ready when all of these hold:

- its record says `step=build` and `kind=leaf`;
- its current revision is approved, or covered by its parent's approval;
- every issue it is blocked by is closed;
- no human is assigned to it;
- it isn't stopped.

Among the ready leaves, the loop takes an urgent one first, then the one that became ready first.

## A build pass

1. The daemon cuts the branch `issuedog/<number>-<slug>` from the base branch's tip, or takes the existing branch when the leaf was built before.
2. The implementer runs in a sandboxed checkout of that branch.
   It is given the node's summary, the parent's summary, and the findings of the last failed check, if any.
3. The implementer commits its work and returns what it did.
4. The daemon moves the node to Verify.

## Verifying a leaf

1. The verify commands from the config run on the branch's head, in the sandbox.
2. If they pass, the verifier runs on the diff against the base branch.
   It checks each done-when item and reports findings.
3. A finding blocks only when it is a defect that users would commonly meet.
   A rarer edge case becomes a follow-up, as [failures.md](failures.md) describes.

If a command fails or a finding blocks, the node moves back to Build, and the next pass gets the findings.
After `loop.max_attempts` passes on one revision, the daemon stops trying, sets out what failed, and assigns a human.

## Opening the pull request

When the checks pass, the daemon pushes the branch and opens a pull request into the base branch.
The node moves to Review.
[merging.md](merging.md) says what the pull request looks like and how it merges.

## Changes during work

- A revision to the node that is being built waits until the build pass ends.
  The next pass then builds the new revision, and the attempt count starts again.
- A stop cancels the running pass at once and leaves the branch as it is.
- A review that asks for changes moves the node back to Build.
  The next pass works on the same branch and the same pull request.
- If the usage limit is hit, the loop waits until the limit lifts and then runs the pass again.
  That pass doesn't count as an attempt.

## Verifying a parent

When all sub-issues of a parent are closed, the conversation loop moves the parent to Verify.
Claude checks in a read-only checkout of the base branch that the parent's outcome is met, item by item.

- If it is met, the daemon posts the result, moves the parent through Review, and closes it.
- If it isn't, the daemon opens a sub-issue for what is missing, and the parent moves back to Build.

This check uses no build slot, so it never waits behind a leaf.
