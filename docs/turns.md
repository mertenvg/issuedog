# The turn loop

Claude interprets each new event, and plain code carries out the result.
Claude never calls GitHub to change state.
It returns one structured decision per turn.
The daemon checks that decision against the role of the people behind it and against the action's trust level before acting.

## Two loops

The daemon runs two loops as separate goroutines.

- **The conversation loop** handles every thread: interpreting, replying, planning and splitting into sub-issues.
  It takes one turn per pass, and reads the repo again before each, so an event that lands while a turn runs is seen by the next turn.
- **The work loop** builds and verifies one leaf at a time, or waits for new work, as [work.md](work.md) describes.

A long build therefore never holds up a reply or a plan.
The loops keep no state of their own, and both read GitHub.
A per-node lock stops them writing the same node at once.
A revision to a node that is being built waits until that build pass ends.
A stop cancels the build at once.
While a build holds a node, Claude is asked once about each new event, to see whether it is a stop; any other decision is thrown away and taken again when the build ends.

Among the nodes with something to do, a reply turn goes before a first turn:

- A **reply turn** is a node with a new event newer than its body: a comment, a 👍, a review or a pull request event.
  A turn the record says Claude owes is one too, and so is a parent's outcome check (see [Events](#events)).
- A **first turn** is a node whose only new event is its body: its opening, or an edit of it, with nothing said since.

After three reply turns in a row, a first turn goes next when one waits, so an untouched issue is never held back for good.
Within each class, the node whose oldest new event is oldest goes first.
A pass that finds nothing to do, or only nodes a build holds whose events Claude was already asked about, takes no turn, and the loop sleeps.

## Events

A turn starts when one of these lands on a node:

- the node is opened, or has no summary comment yet;
- a human writes or edits a comment on the node;
- a human adds a 👍 to the node's body, its summary comment, a comment in which Claude asks for approval, or a collaborator's comment;
- a review, a review comment or a comment lands on the node's pull request;
- the node's pull request closes without merging.

An outsider's events start no turn.
The end of a build pass and a merge start no turn either: plain code handles both.
When the last open sub-issue of a parent closes, plain code starts the parent's outcome check.

A turn also starts without a new event when the record says Claude owes one: a sub-issue's first turn, and the plan after an adoption or a revision.
An issue's `updated_at` doesn't move for a reaction, so the daemon reads the reactions of every node that waits for an approval or an adoption on each pass.

## A turn

1. **Gather.**
   The daemon collects the node's title and body, its summary comment, the new events, and the parent's summary comment.
   It adds the comments just before the new events, up to a bound, for context.
   When a new event came from the leaf's pull request, it adds the pull request's reviews and comments just before the new events too, up to the same bound, merged with the issue's oldest first.
   These earlier comments are humans' and the daemon's own, the daemon's marked as its; outsiders' and other bots' are left out, and so is any that is one of the new events.
   Each earlier comment says which thread it is from: the issue or the pull request.
   Each event carries its author's role, as the daemon read it.
2. **Interpret.**
   Claude runs in a read-only checkout of the base branch and returns one decision.
3. **Check authority.**
   The daemon drops what the people behind the decision have no right to decide.
4. **Say what it understood.**
   Before anything that is hard to undo, the daemon posts Claude's reading of the event.
   For example: “I read this as approval of steps 1–2; step 3 needs your answer below.”
5. **Act or ask.**
   Ambiguous or conflicting input means asking and assigning the human, never guessing.
6. **Update the summary.**
   The daemon edits the summary comment to show the current agreement, and moves `seen` past the handled events.
7. **Pass decisions on.**
   A decision that affects the parent or a sibling is posted as a note on the parent.

Steps 4 to 7 are at most one new comment and one edit: the reading, the reply and the questions go in the same comment.
When the plan needs approval, the daemon appends the approval request to that comment: the revision, a link to the summary and how to approve it; Claude's reply doesn't ask for approval itself.
Claude stays quiet when an event needs no reply.

Where the comment goes depends on where the new events came from:

- When every new event came from the leaf's pull request, and the turn changes no agreement, lists no open question and asks for no approval, the comment is posted on the pull request.
  Nothing is posted on the issue beyond the summary edit.
- When such a turn revises the agreement, asks a question or asks for approval, the comment is posted on the issue, where the summary is.
  The pull request then gets one note that links to that comment and says the discussion continues there.
- When the new events came from both the issue and the pull request, the comment is posted on the issue, with the same note on the pull request.
- When every new event came from the issue, the comment is posted on the issue, and nothing is posted on the pull request.
  A failed run's notice goes on the issue alone too.

The turn's prompt marks each event from the pull request and tells Claude where its reply will be posted.

## Reactions

The daemon reacts to each comment it gives Claude, so its author sees without reading the thread that it was seen and dealt with.
That is a comment on the node, a comment on its pull request, or a review comment on a line of the pull request.

- **👀** goes on each new comment just before Claude runs the turn that is first given it.
  While a build holds the node, Claude is asked again when a new event lands, but a comment that has its 👀 already isn't reacted to again.
- **👍** replaces the 👀 once the turn's writes are done and the record's `seen` has moved past the comment.

A turn that fails leaves the 👀 and adds no 👍, and so does a turn that writes nothing because a build holds the node, or a stop that cancels a build without moving `seen`.
The comment is new again on the next pass, and the turn that handles it swaps the reactions.
A reaction that GitHub refuses is logged and doesn't fail the turn.
The daemon remembers its 👀 reactions only in memory; after a restart, it finds its 👀 on the comment again.
A crash between the turn's writes and the reactions leaves a stale 👀 on a comment that was handled.

Nothing else gets a reaction.
A review has none on GitHub, and neither has the pull request's closing; a 👍 is a reaction already.
The node's body gets none either, since the summary comment is the sign that it was seen.

The daemon's reactions are the App's, and only a person's 👍 counts as an approval or an adoption, so its own 👍 never reads as one.

## Decisions

A decision names the events it rests on.
Those events' authors are the people behind the decision.

| Decision | Meaning | Who must be behind it |
|---|---|---|
| `approve` | A human approved the current revision | An owner, or a codeowner matching the plan's paths |
| `revise` | The outcome, the done-when list or the plan changes | Anyone the daemon shows to Claude; see below |
| `split` | The plan: the node becomes a parent with the listed sub-issues | Nobody; it is Claude's proposal |
| `build` | The plan: the node is a leaf, ready to build | Nobody; it is Claude's proposal |
| `ask` | Claude needs an answer before it can go on | Nobody |
| `adopt` | A human took on a waiting node, in words | An owner or a codeowner |
| `stop` | Work on the node halts until a human says to go on | An owner or a codeowner |
| `resume` | A stopped node goes on | An owner or a codeowner |
| `drop` | The node is closed without being done | An owner, or a codeowner matching the plan's paths |
| `met` | A parent's outcome check, or a turn on a node at Discuss or Plan, found every done-when item met on the base branch | Nobody |
| `wait` | Nothing to do until something else happens | Nobody |
| `none` | The event needs no action | Nobody |

A `revise` carries a new outcome and done-when list without a plan, and moves the node to Discuss.
A `split` or `build` carries the whole agreement with its plan, and moves the node to Plan.
A parent's outcome check that finds something missing is a `split` that adds a sub-issue for each missing part.

A `met` outside an outcome check closes the node as completed in the same turn, since everything it asks for already holds on the base branch.
The turn's comment says which done-when items were checked on the base branch and names the pull request or issue that did the work.
On a node with no agreed done-when list yet, such as a root on its first turn, the `met` carries the outcome and done-when list that were checked, and the summary records them before the close; on a node whose list is agreed, it carries none.
Claude asks instead when any part of the work is left or the request is unclear.
A node at Build, Verify or Review, or a stopped or waiting node, can't end in `met` this way.

Any decision may carry a reply to post.
`none` with a reply is how Claude answers a question that changes nothing.
Any decision may set or clear the urgent flag, which needs an owner or a codeowner behind it.
Any decision may carry `class`, the node's kind: `bug`, `enhancement`, `documentation` or `question`.
Claude sets it once, at the latest on the turn that returns `split` or `build`; once the record holds a class, a `class` on a later decision is ignored.
Only a `drop` carries `closed_as`, why the node is dropped: `duplicate`, `invalid` or `wontfix`.
The daemon adds each as a label on the issue ([nodes.md](nodes.md), Labels).

A 👍 on the summary, on an approval request or on a waiting node's body needs no interpretation, so the daemon acts on it itself.
A 👍 on a collaborator's comment is shown to Claude as that comment, said by the person who gave the 👍.
Agreement in words with a collaborator's comment is the speaker's own input, and needs no decision of its own.

### What a revision needs

A `revise`, `split` or `build` only rewrites the summary comment, which is easy to undo.
The new revision then needs approval when any of these holds:

- the node is a root;
- Claude marks the revision as a change of scope against what the parent's approved plan says;
- one of the events behind it comes from a collaborator and isn't adopted;
- the revision leaves a question open;
- the plan names a sub-issue in another repo.

Otherwise the parent's approval covers it, and the node goes on without waiting for a human.

A plan that names a sub-issue in another repo is filed there in its own words, so a person reads them before anything is filed.
The node's record then gets `scope=own`, even under an approved parent.
In a parent's outcome check, the parent's approval isn't carried over to a plan that names another repo either.

A dependency in another repo, in `blocked_by`, doesn't need that approval: nothing is filed there, only a link on this repo's issue.

Before a `split` or `build` is taken, the daemon checks each sub-issue in another repo against the rules in [planning.md](planning.md), A sub-issue in another repo, and each dependency in `blocked_by` against the same rules, as [planning.md](planning.md), Dependencies beyond the siblings, says; a dependency `#N` that names the issue it is on is refused too.
When one fails, the turn takes no plan: the summary keeps its agreement and revision.
The turn's one comment says which rule failed and names the repo, and the daemon assigns the people it would assign for a question.
The turn isn't counted as a failed run.

### Reading rules for Claude

- “Do not approve” is never approval.
- A hedge, a condition or a question is never approval.
- “Approve part, change the rest” is a `revise` for the changed part plus a question on whether the rest stands; it is not an `approve`.
- Approval of an older revision is not approval of the current one.
- When two humans disagree, the decision is `ask`, with both positions set out, and the owners are assigned.
- When unsure which decision fits, the decision is `ask`.

## Trust levels

| Trust level | Examples | Needs |
|---|---|---|
| Easy to undo | Summary edits, sub-issues, plans, branches, opening a leaf's pull request | Nothing; the daemon acts |
| Changes scope | Approving a plan, dropping or adding work, closing a node that isn't done | An owner's or codeowner's approval |
| Reaches the base branch | Every pull request into it | A human's approving review on the pull request; the daemon then merges |

Closing a node whose done-when items were checked and hold changes no scope, whether it is a parent after its outcome check, a leaf or a node not yet planned, so the daemon does it without asking.

## What each step expects from a turn

| Step | A turn usually ends in |
|---|---|
| Discuss | `ask` while the outcome is unclear; `revise` once it can be written down; then `split` or `build`; `met` when it already holds on the base branch |
| Plan | `approve`, or `revise`, `split` or `build` again after feedback; `met` when it already holds on the base branch |
| Build | `none` or `wait`; `revise` or `stop` when a human steps in |
| Verify | `none` or `wait`; for a parent, the result of the outcome check |
| Review | `revise` when a review asks for changes; `none` otherwise |

Claude may go from Discuss straight to a plan in one turn when nothing needs asking.
