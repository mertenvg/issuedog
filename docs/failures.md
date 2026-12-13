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
A follow-up is blocked by the leaf it came from, so it isn't built until that leaf is closed: its defect is in code that reaches the base branch only when the leaf's pull request merges.

A leaf can be built and verified more than once, as after a change asked for on its pull request.
The verifier is then told which follow-ups were filed from the leaf already, open and closed, and asked not to return those defects again.
No more than six follow-ups are filed from one leaf over all its passes; one past that is logged and not filed.

## A failing run

- A Claude run that fails or returns something the daemon can't read is tried again on the next pass.
- After `loop.max_attempts` failures in a row on one node, the daemon says so on the thread and assigns the owners.
- A usage limit is not a failure.
  Both loops wait until it lifts.

## Stalled nodes

A node the daemon can't go on with doesn't wait in silence.
The daemon assigns the repo's owners and says on the issue what is wrong and how to put it right, once.

### A summary comment someone else edited

Anyone with write access can edit the summary comment, and a record someone else touched may claim an approval nobody gave.
So when the summary comment was last edited by someone other than the daemon, the conversation loop stops working on the node.
On the first pass that finds it, it assigns the owners and posts one comment.
The comment links the summary comment, names its editor and when they edited it, and says the daemon can't trust its record.
It ends with a hidden marker, `<!-- issuedog:stalled asked=<logins> comment=<id> on=tampered -->`, that names the summary comment and the owners.
A later pass that finds that marker in the daemon's own words posts nothing and assigns nobody, whoever is assigned by then.
The daemon takes no turn on the node, changes none of its labels, and never edits the tampered comment.

To put it right, delete the summary comment.
On the next pass the node is new: the daemon writes a new summary at step Discuss and reads the whole thread again.
In the same pass it unassigns the people the marker names who are still assigned, and nobody else.
Editing the comment back doesn't put it right, since that edit is someone else's too.

In a shadow run the same pass logs the comment and the assignment as `shadow: would` lines and writes nothing.

### A leaf its parent's plan doesn't list

A leaf that builds on its parent's approval but isn't in its parent's plan, such as a sub-issue someone moved under another issue, isn't built.
The work loop assigns the owners and says so on the leaf once, with `stalled=unlisted` in its record so it doesn't say it again.
Any of three things puts it right:

- an owner, or a codeowner of what the leaf touches, approves the leaf's current revision on its own thread, in words or with a 👍 on its summary;
- someone moves the leaf back under the issue whose plan lists it;
- the parent's plan is revised to list it.

A turn that changes the stalled leaf's terms makes a revision that has no approval either, so that turn's comment says so once, with the new revision's number and the same three remedies; the people in `asked` stay assigned.
The next work pass then clears `stalled`, unassigns the people it assigned, and builds the leaf as usual.
[work.md](work.md) has the details.

### A pull request that targets another branch

When a leaf's open pull request targets another branch than the base branch, the merge queue doesn't merge it, since the change wouldn't reach the base branch.
It assigns the owners and says so on the leaf once, naming the pull request and both branches, with `stalled=retargeted` in its record so it doesn't say it again.

To put it right, change the pull request's base back to the base branch.
The next merge pass then clears `stalled`, unassigns the people it assigned, and goes on with the pull request as usual.
A pull request closed without merging is taken back the same way, and a turn decides what next.
One merged into the other branch stays stalled, and the leaf isn't finished.
[merging.md](merging.md) has the details.

### A filed issue closed without the work

A sub-issue in another repo is done only once the issue filed for it there is closed as completed ([planning.md](planning.md), A sub-issue in another repo).
When the conversation loop finds a parent at Build, not stopped, with a filed issue that was closed as not planned, deleted, moved to another repo, or whose state can't be read, it assigns the owners and posts one comment on the parent.
The comment names each such issue as `owner/name#N` and what happened to it: closed as not planned, can't be found, moved to `owner/other`, or couldn't be read, with the error.
It says the local sub-issues after it stay blocked until the plan changes, and names the three ways out: revise the plan to drop the sub-issue, to file it again under a new title or in another repo, or to do the work here as a local sub-issue.
The parent's record gets `stalled=filed`, so a later pass on the same cause posts nothing and assigns nobody, whoever is assigned by then.
The loop then goes on with the parent's turn as usual, so its events are still answered.

While the parent is stalled, the work loop holds the leaves after the filed issue, and the parent's outcome check doesn't start.
A turn that makes a new revision of the parent's plan clears `stalled`, and unassigns the people the stall assigned who are still assigned and aren't wanted for the new revision.
Once the new revision is at Build, the next pass reads the filed issues again against its plan, and says so again only when one is still closed without the work.
A pass that finds none closed without the work any more, as after the issue was reopened in its repo, clears `stalled` the same way, unassigns the people the stall assigned, and leaves anyone else.
In a shadow run the same pass logs the comment and the assignment as `shadow: would` lines and writes nothing.
