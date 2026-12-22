# The work loop

The work loop builds and verifies one leaf at a time.
When no leaf is ready, it waits, and logs [the idle line](running.md#startup) that says why.

## Which leaf is next

A leaf is ready when all of these hold:

- its record says `step=build` and `kind=leaf`;
- its current revision is approved, or covered by the approval of a parent whose plan lists it;
- every issue it is blocked by is closed;
- every sub-issue in another repo that its parent's plan puts it after has a filed issue closed as completed;
- every issue in another repo that its plan, or its entry in its parent's plan, names in `blocked_by` is closed, as completed or not planned;
- no human is assigned to it;
- it isn't stopped.

The loop reads the state of each such filed issue and each such dependency through the other repo's API, once per pass.
One not filed yet holds the leaf, and so does one whose state can't be read, which is logged and doesn't fail the pass.
A dependency that is gone or was moved holds the leaf too, and is logged as a warning, since nothing says its work is done.
So a leaf waits on a dependency in another repo even when GitHub refused its link.
A dependency in this repo holds the leaf through its blocked-by link, as any blocker does.
A leaf held so counts among the blocked leaves on the idle line.

Among the ready leaves, the loop takes an urgent one first, then the one that became ready first.

## A leaf its parent's plan doesn't list

A leaf whose plan the parent's approval covers is built only while the parent's plan lists it.
A sub-issue someone moved under another issue has no approval to build on, so the work loop doesn't build it.

The first pass that finds such a leaf ready says so, once:

- it assigns the repo's owners and records them in `asked`;
- it posts one comment that names the parent and the revision of its plan, and says how to put it right;
- it sets `stalled=unlisted` in the record, so later passes on the same cause write nothing.

Any of these puts it right:

- an owner, or a codeowner of what the leaf touches, approves the leaf's current revision on its own thread, in words or with a 👍 on its summary;
- someone moves the leaf back under the issue whose plan lists it;
- the parent's plan is revised to list it.

While the leaf is stalled, a conversation turn keeps the people in `asked` assigned, and takes an approval of its revision though the leaf is past Plan.
A turn that changes the leaf's terms while it is stalled makes a new revision that has no approval either, so the turn's comment says so once: it names the new revision and the same three ways to put it right.
A turn that keeps the terms, or after which the revision is approved, says nothing of it.
The first work pass that finds the leaf covered again clears `stalled`, unassigns the people in `asked` who are still assigned, and leaves anyone else.
The leaf then goes on from the step it stalled at, on that pass when nobody else is assigned to it.
An approval doesn't move it back to Build or reset its attempts, so a leaf stalled at Verify is re-verified rather than rebuilt.
The work loop changes `stalled` only when it says `unlisted`.

## A build pass

1. The daemon cuts the branch `issuedog/<number>-<slug>` from the base branch's tip, or takes the existing branch when the leaf was built before.
2. The implementer runs in a sandboxed checkout of that branch.
   It is given the node's summary, the parent's summary, and the findings of the last failed check, if any.
3. The implementer commits its work and returns what it did.
4. The daemon pushes the commits to the leaf's branch, passing or not, so the next pass goes on from them.
5. The daemon moves the node to Verify.

The implementer may find that the base branch lacks the work of another issue of this repo that the leaf needs merged first.
When it can name that issue, it lists it, as `#N`, in its result's `needs`, rather than saying it is `blocked`, and commits nothing.
The daemon then makes the leaf blocked by each issue on GitHub, and posts one comment on the leaf that names them: `This leaf needs #12 and #15 merged first. I've marked it blocked by them and will build it once they close.`
The pass counts as no attempt: the node stays at Build, its record's attempt count is as it was before the pass, and nothing the run committed is pushed.
The loop then skips the leaf as it does any leaf blocked by an open issue, counting it among the blocked leaves on the idle line, and builds it on the first pass after the last of them closes.
An entry that is the leaf itself, its parent, a closed issue, a pull request, an issue moved to another repo or one GitHub says doesn't exist fails the pass, as a failed check does, and its findings name each such entry and why; nothing is linked then.
Any other fault reading an entry, such as GitHub failing to answer, ends the pass before anything is written: the leaf keeps its attempt count, nothing is posted, the daemon's log has the cause, and a later pass builds the leaf again.

## Verifying a leaf

1. The verify commands from the config run on the branch's head, in the sandbox.
2. If they pass and the config has an `app` section, the daemon starts the app in the verifier's checkout.
   `app.start` runs through the shell as the agent user, in its own process group, with the environment the verify commands get.
   The daemon asks `app.url`, through no proxy, until any HTTP response comes.
   An app that hasn't answered within `app.ready_timeout` is killed and fails the pass; one that exits before it answers fails it at once.
   Its findings say so and quote the last 1,000 characters of its output.
   A repo without the section starts no app.
3. The verifier runs on the diff against the base branch.
   Its working tree holds the base branch's version of Claude's configuration, whatever the branch did to it, and the change to it is in the diff ([config.md](config.md#claudes-configuration)).
   The verifier leaves those paths as they are.
   It checks each done-when item and reports findings.
   When the run ends, also when it fails or the pass is cancelled, the app's process group is killed.
4. With an app, the verifier also checks its flows in a browser.
   Its run gets one MCP server, and only that one: the Playwright MCP server, with Playwright's Chromium headless at a fixed 1280×720 viewport, through the egress proxy but for loopback, which it reaches directly.
   Its prompt names `app.url` and asks it to go through each flow the leaf's outcome describes, or, when the outcome describes none, to check that the start page renders.
   Before each screenshot it waits until the page has settled.
   It saves one screenshot per flow in its checkout, as `.issuedog/screenshots/<flow>.png`, the flow's name in lowercase words joined by hyphens: `start-page.png` for the start page.
   Its result lists each flow with its name, whether it passed and its screenshot's path.
   A flow that didn't pass blocks, as an unmet done-when item does, and is listed with its screenshot in the findings.
   A repo without the section gets no browser, and the verifier's prompt and result are as they are without one.
5. The verifier's prompt lists the repo's attention rules ([config.md](config.md)), and its result may have an `attention` list: each changed file whose change deserves a closer look and that no rule names, with its `path`, a one-line `why`, and, when it points at one, the `line` of the file at the head.
   These items never block; what blocks is a finding.
   [Opening the pull request](#opening-the-pull-request) says how they become comments.
6. A finding blocks only when it is a defect that users would commonly meet.
   A rarer edge case becomes a follow-up, as [failures.md](failures.md) describes.

If a command fails, the app isn't ready, a flow fails or a finding blocks, the node moves back to Build.
The daemon posts the findings on the leaf's thread, and the next pass is given them.
After `loop.max_attempts` passes on one revision, the daemon stops trying and asks on the thread how to go on.
It assigns the people who can approve the leaf, and the question stays open in the summary until one of them answers.
When the leaf has an open pull request, the daemon also posts one comment on it that links the findings comment, so its reviewers see the pass failed: `Build pass 2 of 3 didn't pass. The findings are on the issue: <link>.`
When it stops trying, that comment ends `I've stopped trying and asked there how to go on.`
This holds for every failed pass: one whose checks failed, a failed re-check after the base branch was merged in, and one where a step of the daemon's own failed.

### Screenshots

When the verifier's run of a repo with an `app` section ends without failing, the daemon looks at what it saved under `.issuedog/screenshots/` in its checkout, which is the branch's head, so a screenshot lands over the version already on the branch.

1. Each screenshot that has a version at HEAD is compared with it, both decoded as PNG.
   When the two are the same size and fewer than one pixel in ten thousand differs by more than 16 of 255 in any channel, the difference is rendering noise: the HEAD version is restored and the screenshot isn't committed.
   One that differs more, differs in size, isn't a PNG or has no version at HEAD is committed.
   A deleted screenshot is restored, and anything but a regular file is left out.
2. What still differs is committed as one commit on the checkout's HEAD, by the App's bot identity, the one a build run commits under, and holds nothing outside `.issuedog/screenshots/`.
   The daemon makes it as the agent user, as it bundles a build run's commits, and hands it off the same way.
   When no screenshot changed, no commit is made.
3. If the verifier's result blocks, nothing more happens: the commit isn't pushed.
   Otherwise the daemon pushes it to the leaf's branch, on the implementer's head.
   It is the commit that passed: the daemon records it and posts the `issuedog/verify` check on it.
   The verify commands don't run again, since it differs from the commit they checked only under `.issuedog/screenshots/`.
   When no commit was made, the implementer's head is the commit that passed.

The screenshots merge with the change, so a later pull request that changes a screen shows its before and after in the Files tab.
The pull request shows them in a comment of their own, as [merging.md](merging.md) describes.

## Opening the pull request

When the checks pass, the daemon opens a pull request from the branch into the base branch, or updates the one the leaf has.
It records the commit that passed, the screenshot commit when there is one, and posts the `issuedog/verify` check on it, so a ruleset can require that check.
The node moves to Review.
When the leaf had an open pull request already and the pass pushed new commits, the daemon then posts one comment on it that says what they change, from the implementer's report, and names the owners and codeowners whose reviews and comments the implementer was given, each once, in the order they spoke: `Build pass 2 pushed new commits for the review by @olga and @carl: Renames the handler.`
A pass given no review words says only what changed; the pass that opens the pull request posts no such comment.
[merging.md](merging.md) says what the pull request looks like and how it merges.

The verifier's `attention` items become review comments on the pull request, once the comments of the attention rules are written ([merging.md](merging.md)).
An item whose path the pull request doesn't change, leaving out `.issuedog/screenshots/**`, is left out, and items that come to the same comment are one.
Each comment reads `**Look closer:**` and the item's why, and carries the marker `<!-- issuedog:attention verifier -->`.
It is on the item's line when the diff between the merge base and the head adds or changes that line, and on the file otherwise.
A comment of the daemon's with that marker from an earlier pass that the new result repeats, on the same file and line, is kept; every other one is deleted.
The verifier's result never deletes a rule's comment, and the label `pr:attention` follows all attention comments of the daemon's, the rules' and the verifier's.

A step of the daemon's own can fail after the implementer's run: pushing the branch, running the verify commands, pushing the screenshots, opening the pull request, writing its screenshots comment, posting the check or posting the comment that says what the pass pushed.
That counts as a pass that didn't pass, with a comment that says which step failed, so it ends in the same question after `loop.max_attempts` passes.
The cause is in the daemon's log, not in the comment.
The verifier's follow-ups are filed last, once the node is in Review, so a pass that is tried again doesn't file them twice.

## Runs that overlap

A conversation turn and a build or a verify run can be under way at the same time, all as the agent user.
When a run ends alone, the daemon kills every process of the agent user, so nothing a run started outlives it.
When another run is under way, it kills only the ended run's own process group, and what escaped that group is killed when a run next ends alone.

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
A sub-issue in another repo counts only once its filed issue is closed as completed, as read through that repo's API on the pass.
One not filed yet holds the check, and so does one whose state can't be read, which is logged.
Claude checks in a read-only checkout of the base branch that the parent's outcome is met, item by item.

- If it is met, the daemon posts the result, moves the parent through Review, and closes it.
- If it isn't, the daemon opens a sub-issue for what is missing, and the parent moves back to Build.

This check uses no build slot, so it never waits behind a leaf.
