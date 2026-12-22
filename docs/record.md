# The summary comment and the state record

Each node has one summary comment, written and edited by the daemon.
It shows the current agreement to humans and holds the node's state record for the daemon.
The issue body stays exactly as its author wrote it.

## What the summary shows

The summary comment has these sections, in this order:

- **Outcome.**
  What will be true when the node is done, in a few sentences.
- **Done when.**
  A list of checks that can each be answered yes or no.
- **Plan.**
  For a parent, the list of its sub-issues with their numbers and order.
  A sub-issue in another repo shows its repo and, until it is filed, the title, outcome and done-when list that will be filed, word for word.
  Once filed, it shows the issue as `owner/name#N`, a link to it.
  For a leaf, the approach in a few sentences and the paths it expects to touch.
  A leaf, and a sub-issue in this repo, also shows the issues it depends on beyond its siblings ([planning.md](planning.md)), each `#N` or a link to `owner/name#N`.
  Empty until the node is planned.
- **Open questions.**
  The questions still waiting for a human, or none.
- **Status.**
  One line: the step, the revision, who approved it, if anyone, and why the node stalls, if it does.

The summary is rewritten in place on every change, so it always shows the current agreement and nothing older.

## The state record

The summary comment ends with two hidden markers.
The first holds the agreement as data, and the second holds the record:

```
<!-- issuedog:agreement data=eyJvdXRjb21lIjoi… -->
<!-- issuedog:node step=plan kind=leaf rev=3 changed=2026-12-10T09:00:00Z approved=3 by=octocat scope=own seen=2026-12-10T09:05:12Z -->
```

The visible sections are written from the agreement marker and are never read back.
That way no text in the agreement can be mistaken for a section or a marker.

| Field | Meaning |
|---|---|
| `step` | `discuss`, `plan`, `build`, `verify` or `review` |
| `kind` | `parent` or `leaf`; absent until the node is planned |
| `rev` | The revision of the agreement, starting at 1 |
| `changed` | When the current revision was written |
| `approved` | The revision that was approved; absent when none is |
| `by` | Who approved it |
| `scope` | `own` when the node's plan needs its own approval, `parent` when the parent's approval covers it |
| `seen` | The time of the newest event the daemon has handled on this node |
| `seen_ids` | The handled events that carry exactly the `seen` time |
| `pr` | A leaf's pull request number, once opened |
| `covers` | The commit of a leaf's branch that the pull request's approval covers |
| `passed` | The commit of a leaf's branch that last passed the verify commands and the verifier |
| `attempt` | The number of build passes made for the current revision |
| `fails` | The number of runs that failed in a row on this node |
| `urgent` | `1` when an owner or codeowner said the node is urgent |
| `stopped` | `1` while a human's stop holds the node |
| `waiting` | `1` on a node that needs adopting and hasn't been |
| `adopted` | Who adopted a waiting node |
| `owed` | `1` when Claude owes the node a turn though no event is new |
| `asked` | The people the daemon assigned to the node |
| `class` | The node's kind, `bug`, `enhancement`, `documentation` or `question`; absent until a decision first sets it, and kept so the daemon adds the kind label exactly once |
| `closed_as` | Why a dropped node was dropped, `duplicate`, `invalid` or `wontfix`; kept so the daemon adds the drop label exactly once |
| `stalled` | Why the daemon can't go on with the node: `unlisted` for a leaf that builds on its parent's approval but isn't in its parent's plan ([work.md](work.md)); `filed` for a parent at Build with an issue filed in another repo that was closed without the work ([failures.md](failures.md)); absent when nothing stalls it |

## Rules

- Only a marker in a comment written by the daemon's App account counts.
  A marker anyone else writes is ignored.
- The first such comment on a node is its summary comment.
  A node without one is new, and its first turn creates it.
- The revision goes up by one whenever the outcome, the done-when list or the plan changes.
  The plan includes its sub-issues, its paths and the pull request's title.
  A change of revision clears the approval.
- A change that touches only the open questions, a sub-issue's number, the issue filed for a sub-issue in another repo, the status line or the record keeps the revision.
  The agreement holds that issue as the sub-issue's `filed`, `owner/name#N`, beside its number and outside the terms an approval covers, as the number is.
  A sub-issue's `repo` is one of the terms.
- An event is new when its time is after `seen`, or equal to `seen` and not listed in `seen_ids`.
  An edited comment counts as a new event at the time of its edit.
  Its words are then its editor's, not its first author's: anyone with write access can edit another's comment.
  A comment on a line of a pull request's diff counts at the time its review was submitted, never earlier.
  One drafted in a pending review before a turn and submitted after it is then read by the next turn.
- Any other comment of the daemon's that someone else edited is no longer its word: a marker in it isn't read.
  What Claude writes is escaped before it is posted, so quoted text can't become a marker.
- A summary comment that someone other than the daemon edited last is not read.
  The daemon leaves that node alone until the comment is deleted, which makes the issue a new node.
  It assigns the owners and says so on the issue once, and unassigns those it assigned when the node starts over (docs/failures.md, Stalled nodes).
- A pass reads up to a moment just before it started, and an event newer than that waits for the next pass.
  The thread, the reactions and the pull request are read at different moments, so this keeps a late read from hiding an older event.
- The daemon writes the record and the visible text in one edit, so they never disagree.
- If the summary comment is deleted, the daemon writes a new one at step Discuss and says so on the thread.
