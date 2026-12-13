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
**Checks:** `go vet` ✓ · `golangci-lint` ✓ · `go test` ✓ · verifier review ✓
**Claude configuration:** `.claude/settings.json` · `CLAUDE.md`

Closes #NNN
```

- One line each for what, why and checks.
- When the verifier took screenshots of the app's flows, the Checks line ends `verifier review ✓ · screens ✓`; otherwise it is as above.
- When the change touches Claude's configuration ([config.md](config.md#claudes-configuration)), the body has one more line after Checks that lists those files, such as the Claude configuration line above, so the person approving sees that the change alters the instructions runs work under.
  A pull request that touches none has no such line.
- Details stay in the linked issue and the check logs, not in the body.
- The daemon assigns the pull request to the people who can approve it, and not the issue.
  Who they are is worked out from the paths the pull request changes, leaving out `.issuedog/screenshots/**`: the screenshots are the daemon's, so they ask nobody's approval.
- The daemon matches the same paths against the config's `attention` rules ([config.md](config.md)), so the approver meets the warning where the change is.
  On each matched file it posts one review comment, on the file and not on a line, that starts `**Look closer:**`, gives the reason of every rule the file matched, each on its own line, and carries the marker `<!-- issuedog:attention -->`.
  Each pass that opens or updates the pull request writes them from its diff: a comment of the daemon's with that marker that says the same on the same file is kept, one whose file no longer matches a rule or left the diff is deleted, and a matched file without one gets one.
  A comment of the daemon's whose marker has fields isn't a rule's, and the pass leaves it alone.
  While any attention comment of the daemon's is on the pull request, it carries the label `pr:attention`, so it stands out in the list of pull requests; the pass removes the label when none is.
  The body gets no list, and the comments and the label change neither who is assigned nor what a merge needs.
- The comments and the label follow the branch when someone else pushes to it, too.
  On each pass the merge queue reads every open pull request of a leaf at Review and the paths it changes, and matches them, leaving out `.issuedog/screenshots/**`, against the `attention` rules.
  It deletes the rules' comments that no longer hold, posts the ones missing at the head, and sets or removes `pr:attention` the same way as above, so a push by a person that adds or takes away a match shows on the next merge pass.
  The merge pass has no verifier's result, so it keeps the verifier's comments ([work.md](work.md#opening-the-pull-request)) as they are, and deletes one only when its file left the diff.
  A pull request whose comments and label are right already gets no write, and a leaf a build pass holds is left to that pass, which writes them itself.
  A failure on the way is logged and holds nothing: nothing in the queue reads the comments or the label to decide a merge, and the merge order and approval rules are as below.
- When the verifier took screenshots, the daemon writes one comment on the pull request that shows each of them, with the flow's name and ✓ or ✗.
  Each image's URL names the branch's head after the pass, so the comment shows the screens as the pull request has them.
  The comment carries the marker `<!-- issuedog:screens -->`; a later pass finds it by that marker and edits it, and writes nothing when it would say the same.
  [work.md](work.md#screenshots) says how the screenshots are committed.
- A later pass that pushes new commits to the open pull request and passes its checks posts one comment on it that says what they change and for whose review: `Build pass 2 pushed new commits for the review by @olga and @carl: Renames the handler.`
  It names the owners and codeowners whose reviews and comments the implementer was given, each once, in the order they spoke; a pass given none says only what changed.
  The pass that opens the pull request posts no such comment.
- A pass that fails while the pull request is open posts its findings on the issue, as [work.md](work.md#verifying-a-leaf) says, and one comment on the pull request that links them: `Build pass 2 of 3 didn't pass. The findings are on the issue: <link>.`

## Approval

- A pull request needs one approving review from an owner, or from a codeowner matching the files it changes.
- The repo's branch protection should require one approval too, so nothing merges around the daemon.
  The daemon merges as the App, without an admin bypass.
- A review that asks for changes or says something, a review comment or a comment on the pull request is an event on the node, handled by a turn.
  When all of a turn's new events came from the pull request, and it changes no agreement, asks no question and asks for no approval, its comment is posted on the pull request, and nothing on the issue.
  Otherwise the comment is posted on the issue, and when any new event came from the pull request, the pull request gets one note that links to that comment and says the discussion continues there (turns.md, A turn).
- A bare approval is read by the merge queue alone.
- An approval covers the commit it was given on, and every commit the daemon itself adds after it, as the next section says.

## Keeping an approval

A pull request merges only when its branch holds the base branch's tip.
The squashed commit then has exactly the tree that was checked, so the base branch stays green by construction.

When the next pull request to merge is behind the base branch, the daemon merges the base branch into its branch.

- If the merge is clean, the approval stands.
  The daemon made the merge itself, mechanically, so it records the merge commit as the commit the approval covers.
  The work loop then runs the verify commands on the new head, and posts the `issuedog/verify` check on it when they pass; the verifier doesn't run again, since the change is the one it saw.
- If the merge conflicts, the node moves back to Build, and the implementer resolves the conflict.
  The approval stands: once the build pass has passed the verify commands and the verifier, the pull request merges without anyone approving again.
  The same holds for any other build pass after an approval.
  An approver who wants to see the result first asks for changes; that review undoes their approval until they approve again.
- If anyone else pushes to the branch after the approval, the approval no longer covers the head, and the daemon says so on the pull request.

Only one pull request is brought up to date at a time, and none while another is being checked.
That way no check runs on a head that another merge would move again.

The repo must not dismiss approvals when new commits are pushed, or a clean update would lose them.

## The merge order

A pull request can merge when all of these hold:

- an owner, or a codeowner matching its changed files, approved it, and none of them asks for changes in a newer review of their own;
- the approval covers its head;
- its branch holds the base branch's tip;
- the verify commands passed on its head;
- GitHub accepts the merge, which includes the repo's required checks.
- the leaf isn't stopped, and its pull request still targets the base branch ([A pull request that targets another branch](#a-pull-request-that-targets-another-branch)).

The daemon reads the leaf's record once more just before it merges, so a stop written during the pass wins.
A review that was dismissed leaves its author with no review that counts.

Among those, the daemon merges one per pass, in this order:

1. an urgent node's pull request;
2. the pull request least likely to conflict: the one that shares the fewest changed files with the other open pull requests;
3. the oldest approval.

A pull request that others are blocked by needs no rule of its own: a blocked leaf isn't built until its blockers are closed.

The daemon squash-merges, with the pull request's title as the commit's subject.

## After the merge

- GitHub closes the leaf through `Closes #NNN` when the base branch is the default branch.
  On any other base branch the daemon closes the leaf itself.
- The daemon deletes the leaf's branch.
- A pull request that a human merged by hand is finished the same way.
- When the leaf is a root and the config says `tags: semver`, the daemon then tags the base branch with its next version ([tagging.md](tagging.md)).

## A pull request that targets another branch

Someone can change a leaf's pull request to target another branch than the base branch.
Merged there, the leaf's change wouldn't reach the base branch, so the daemon doesn't merge it.

The first pass that finds the leaf's open pull request targeting another branch says so, once:

- it assigns the repo's owners and records them in `asked`;
- it posts one comment on the issue, not on the pull request, that names the pull request and both branches and says to change the pull request's base back to the base branch;
- it sets `stalled=retargeted` in the record, so later passes on the same cause write nothing.

The first pass that finds the pull request targeting the base branch again, or closed without merging, clears `stalled` and unassigns the people in `asked` who are still assigned, and nobody else.
On that same pass the leaf goes on as before: a retargeted pull request is reviewed and can merge, and a closed one is left to a turn.
A pull request merged into another branch stays stalled, and its leaf isn't finished, since its change isn't on the base branch.
The merge queue changes `stalled` only when it says `retargeted`.

## A dropped leaf

When a leaf is dropped, alone or with its parent, the daemon closes its open pull request without merging it, says why on it, and deletes its branch.
