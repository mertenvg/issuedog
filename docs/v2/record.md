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
  For a leaf, the approach in a few sentences and the paths it expects to touch.
  Empty until the node is planned.
- **Open questions.**
  The questions still waiting for a human, or none.
- **Status.**
  One line: the step, the revision, and who approved it, if anyone.

The summary is rewritten in place on every change, so it always shows the current agreement and nothing older.

## The state record

The summary comment ends with a hidden marker that holds the record:

```
<!-- issuedog:node step=plan kind=leaf rev=3 changed=2026-12-10T09:00:00Z approved=3 by=octocat seen=2026-12-10T09:05:12Z -->
```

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
| `attempt` | The number of build passes made for the current revision |
| `urgent` | `1` when an owner or codeowner said the node is urgent |
| `adopted` | Who adopted a waiting node; absent on a node that never waited |
| `paths` | The paths the plan expects to touch, encoded |

## Rules

- Only a marker in a comment written by the daemon's App account counts.
  A marker anyone else writes is ignored.
- The first such comment on a node is its summary comment.
  A node without one is new, and its first turn creates it.
- The revision goes up by one whenever the outcome, the done-when list or the plan changes.
  A change of revision clears the approval.
- A change that touches only the open questions, the status line or the record keeps the revision.
- An event is new when its time is after `seen`, or equal to `seen` and not listed in `seen_ids`.
  An edited comment counts as a new event at the time of its edit.
- The daemon writes the record and the visible text in one edit, so they never disagree.
- If the summary comment is deleted, the daemon writes a new one at step Discuss and says so on the thread.
