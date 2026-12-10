# Failures and follow-ups

Nothing the daemon files is ever left without a parent.
A failure or a follow-up becomes a sub-issue of the conversation that caused it.

## A leaf that can't be built

When a leaf fails its checks `loop.max_attempts` times on one revision, the daemon files nothing.
It sets out what failed on the leaf's own thread, assigns a human, and waits for their answer.

## A leaf its parent's plan doesn't list

A leaf that builds on its parent's approval but isn't in its parent's plan, such as a sub-issue someone moved under another issue, isn't built.
The work loop assigns the owners and says so on the leaf once, with `stalled=unlisted` in its record so it doesn't say it again.
Any of three things puts it right:

- an owner, or a codeowner of what the leaf touches, approves the leaf's current revision on its own thread, in words or with a 👍 on its summary;
- someone moves the leaf back under the issue whose plan lists it;
- the parent's plan is revised to list it.

The next work pass then clears `stalled`, unassigns the people it assigned, and builds the leaf as usual.
[work.md](work.md) has the details.

## A parent whose outcome isn't met

When a parent's outcome check finds something missing, the daemon opens a sub-issue for it under that parent.
The sub-issue names the done-when items that failed.
Its plan is covered by the parent's approval, since it adds no scope.

## A broken base branch

The daemon merges a pull request only when its branch holds the base branch's tip and the verify commands passed on that head.
The merge therefore can't break the base branch: the commit it writes has the tree that was checked.

The base branch can still break when someone pushes to it or merges into it outside the daemon.
The next leaf to be built or brought up to date then fails its verify commands, and its findings show the failure.
The daemon doesn't look for the push that caused it; the human who is assigned after the failed passes decides what to do.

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
