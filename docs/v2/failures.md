# Failures and follow-ups

Nothing the daemon files is ever left without a parent.
A failure or a follow-up becomes a sub-issue of the conversation that caused it.

## A leaf that can't be built

When a leaf fails its checks `loop.max_attempts` times on one revision, the daemon files nothing.
It sets out what failed on the leaf's own thread, assigns a human, and waits for their answer.

## A parent whose outcome isn't met

When a parent's outcome check finds something missing, the daemon opens a sub-issue for it under that parent.
The sub-issue names the done-when items that failed.
Its plan is covered by the parent's approval, since it adds no scope.

## A broken base branch

When the verify commands fail on the base branch after a merge, the daemon:

1. stops merging;
2. opens a sub-issue under the parent of the leaf whose merge broke it, or reopens that leaf when it is a root;
3. marks the sub-issue urgent, so it is built and merged first;
4. starts merging again once the verify commands pass on the base branch.

If the base branch was already broken before that merge, the sub-issue goes under the conversation whose merge first broke it, as far back as the daemon can tell.
If it can't tell, the daemon opens the sub-issue under the latest merged leaf's parent and says so.

## Follow-ups

A verifier finding that doesn't block becomes a follow-up: a sub-issue of the leaf's parent, or of the leaf itself when it is a root.
A follow-up is a node that waits.
Claude plans nothing for it until an owner or a codeowner adopts it with a 👍, and the daemon assigns the owners until then.
Follow-ups under a parent don't hold up the parent: its outcome check ignores sub-issues that still wait for adoption.

## A failing run

- A Claude run that fails or returns something the daemon can't read is tried again on the next pass.
- After `loop.max_attempts` failures in a row on one node, the daemon says so on the thread and assigns the owners.
- A usage limit is not a failure.
  Both loops wait until it lifts.
