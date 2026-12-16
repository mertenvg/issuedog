# Nodes

Every issue the daemon works on is a node.
There is one kind of node, and nodes nest as deep as the work needs.
There are no fixed epic, story or task levels.

## Which issues are nodes

- An open issue opened by an owner or a codeowner is a root node.
- A sub-issue of a node is a node, whoever opened it, once the rules below let it start.
- An issue or sub-issue opened by a collaborator, or opened by the daemon as a follow-up, is a node that waits.
  Claude discusses it, but plans nothing until an owner or a codeowner adopts it with a 👍 on the issue body.
- An issue the daemon's App filed here from another repo, whose body ends with the hidden marker that names that repo, is a node that waits when this repo's `repos` list in [config.md](config.md) names that repo.
  When the list doesn't name it, the issue is not a node, and the daemon leaves it alone as it does an outsider's.
  An issue by the App whose body someone else edited since carries no marker the daemon trusts, so it is a node that waits.
- An issue opened by anyone else is not a node, and the daemon leaves it alone.
- A pull request is never a node.

[roles.md](roles.md) says who is an owner, a codeowner and a collaborator.

## The five steps

Every node moves through the same steps, in this order:

1. **Discuss.**
   Claude and the humans agree on the outcome the node should reach.
2. **Plan.**
   Claude decides whether the node holds more than one releasable part.
   If it does, the plan splits the node into sub-issues, one per part.
   If it doesn't, the node is a leaf.
   [planning.md](planning.md) has the rules.
3. **Build.**
   A leaf is implemented on its own branch.
   A parent waits here while its sub-issues go through their own steps.
4. **Verify.**
   A leaf's branch is checked by the verify commands and by a verifier run.
   A parent is checked on the base branch against its agreed outcome, once all its sub-issues are closed.
5. **Review.**
   A leaf's pull request waits for a human's approval and is then merged.
   A parent's result is posted on its thread, and the parent is closed.

A closed node is done, and there is no label for it.
A node can move back a step: a revision moves a planned node back to Plan, and a failed check moves a node back to Build.

## Leaves and parents

- A leaf is the smallest part of an issue that can be verified and released on its own without degrading the product.
- The size of the pull request is not a criterion.
  “Update the spec”, “add the feature flags” and “build the feature behind the flags” are three leaves, even though the first ships nothing users see.
- A leaf gets exactly one pull request, into the base branch.
- A parent has no branch and no pull request of its own.
- A parent finishes when all its sub-issues are closed and Claude has checked on the base branch that the parent's agreed outcome is met.

## Limits

GitHub allows 100 sub-issues per parent and 8 levels of nesting.
The planner keeps well inside both: at most 20 sub-issues per parent and 5 levels.
A plan that would need more is split differently or raised as a question.

## Labels

Labels only record where a node is, so humans and dashboards can filter.
The daemon never reads a label to decide what to do.
The state record in the summary comment decides, as [record.md](record.md) describes.

| Label | Meaning |
|---|---|
| `issuedog:discuss` | The outcome is being agreed |
| `issuedog:plan` | A plan is being written or waits for approval |
| `issuedog:build` | A leaf is being built, or a parent's sub-issues are in progress |
| `issuedog:verify` | The node is being checked |
| `issuedog:review` | A leaf's pull request waits for approval or for its merge |
| `issuedog:urgent` | An owner or codeowner said the node is urgent |
| `issuedog:subtask` | The node is a sub-issue of another node |

The daemon sets exactly one step label on an open node and removes the others.
The daemon sets `issuedog:subtask` on every open node that has a parent issue, so `-label:issuedog:subtask` in GitHub's issue search lists root issues only.
A step, urgent or subtask label a human changes by hand is put back on the next pass.
The daemon's labels started with `node:` before; it removes the old `node:*` step and urgent labels from a node, open or closed, on its next pass.

Beside these, a node carries GitHub's default labels that say what kind of work it is, and why it was dropped when it was.

| Label | Meaning |
|---|---|
| `bug` | Kind: something doesn't work as it should |
| `enhancement` | Kind: something new, or a change to what is there |
| `documentation` | Kind: the docs change |
| `question` | Kind: someone asks something |
| `duplicate` | Drop: another issue covers the node |
| `invalid` | Drop: the node doesn't hold, or isn't the repo's to do |
| `wontfix` | Drop: the node won't be done |

Claude chooses the kind once, at the latest when it plans the node, and the drop label when a human has the node dropped ([turns.md](turns.md), Decisions).
The daemon adds each once, on the pass that first records it ([record.md](record.md)).
These labels are information, not state: once added, the daemon never changes, removes or restores one.
A human who edits one by hand has the last word, and a closed node keeps them while it loses its step, urgent and subtask labels.

## Issues from v1

An open issue that carries one of v1's `stage:*` labels is not a node yet.
The daemon leaves it alone until a human removes that label ([running.md](running.md), Cutover from v1).
