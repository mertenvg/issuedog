# Merging

Each leaf's pull request goes straight into the base branch.
There are no parent branches to keep in step.
A human approves the pull request, and the daemon merges it when it is next in the merge order.
Every leaf can be released on its own, so the base branch never holds half a feature.

## The pull request

The title is the one the plan named, starting with `feat:`, `fix:` or `chore:`.
The body is a short summary, so a reviewer can take it in at a glance:

```markdown
**What:** Adds the `conversation.v2` feature flag, off by default.
**Why:** Lets the conversation loop ship dark (part of #NNN).
**Checks:** go vet ✓ · golangci-lint ✓ · go test ✓ · verifier review ✓

Closes #NNN
```

- One line each for what, why and checks.
- Details stay in the linked issue and the check logs, not in the body.
- The daemon assigns the pull request to the people who can approve it, and not the issue.

## Approval

- A pull request needs one approving review from an owner, or from a codeowner matching the files it changes.
- The repo's branch protection should require one approval too, so nothing merges around the daemon.
  The daemon merges as the App, without an admin bypass.
- A review that asks for changes, a review comment or a comment on the pull request is an event on the node, handled by a turn.
- An approval covers the commit it was given on.

## Keeping an approval through an update

After each merge, the daemon updates every other open pull request by merging the base branch into its branch.

- If the merge is clean, the approval stands.
  The daemon checks this itself: the branch's new head must be exactly the mechanical merge of the approved commit and the base branch.
- If the merge conflicts, the node moves back to Build, and the implementer resolves the conflict.
  The result needs approval again, because the approval no longer covers what changed.

The repo must not dismiss approvals when new commits are pushed, or a clean update would lose them.

## The merge order

A pull request can merge when it is approved, its approval still stands, the verify commands passed on its head, and GitHub's required checks are green.

Among those, the daemon merges one at a time, in this order:

1. a pull request that others are blocked by, before the ones it blocks;
2. an urgent node's pull request;
3. the pull request least likely to conflict: the one that shares the fewest changed files with the other open pull requests;
4. the oldest approval.

The daemon squash-merges, with the pull request's title as the commit's subject.
After each merge it starts again from the top, against the new base branch.

## After the merge

- GitHub closes the leaf through `Closes #NNN` when the base branch is the default branch.
  On any other base branch the daemon closes the leaf itself.
- The daemon deletes the leaf's branch.
- The verify commands run on the base branch's new tip.
  A failure there is handled as [failures.md](failures.md) describes.
