# Decisions made while building v2

The owner asked for v2 to be built to completion without stopping for questions.
This file lists every judgement call made along the way, newest last, so each can be reviewed and overruled later.
Each entry says what was chosen, why, and what to change to undo it.

## Spec (leaf 1)

1. **Owner means the repo's admin role.**
   Codeowner means named in CODEOWNERS with write access.
   Why: GitHub already holds both, so nothing new has to be configured.
   To undo: change `roles.md` and `internal/authority`.
2. **A sub-issue's plan is covered by its parent's approval** unless it changes scope, rests on an unadopted collaborator comment, or leaves a question open.
   Why: the trust level is named “changes scope”, and asking for approval at every level would assign a human far more often than needed.
   To undo: start every sub-issue with `scope=own`.
3. **A parent whose outcome check passes is closed without asking.**
   Why: finishing agreed work changes no scope.
4. **Outsiders' comments are not shown to Claude.**
   Why: on a public repo they are the easiest way to inject instructions.
5. **`base_branch` is a config key from the start.**
   Why: it costs one key, and v1's missing one is what #1355 is about.
6. **v1's daemon stays in the tree until v2 is wired in.**
   Why: every pull request then leaves a working binary, and v1's code is there to read.
7. **The planner's own limits are 20 sub-issues per parent and 5 levels**, well inside GitHub's 100 and 8.
8. **The end of a build pass and a merge are handled by plain code, not by a turn.**
   Why: neither needs interpreting.

## The node model (leaf 2)

9. **The agreement is stored as data in a hidden marker, and the visible sections are written from it.**
   Why: parsing the visible text back would break as soon as Claude's text contained a heading or a marker.
   The data is base64 JSON, so nothing in it can end the marker.
10. **Tests use a small helper package, `internal/is`, on the standard library.**
    Why: v1 has no assertion library, and adding one changes `go.mod`, which v1 treats as an escalation path.
11. **A summary comment the daemon can't read is an error, not a new node.**
    Why: writing a second summary over a damaged one would lose the agreement silently.
12. **An event's ID is a letter plus GitHub's own ID** (`c` comment, `r` reaction, `b` body, `v` review, `l` review comment, `s` sub-issue, `p` pull request).
    Why: short enough to list in the record's cursor.

## Roles and authority (leaf 3)

13. **A plan's path may be a glob, and it is matched against CODEOWNERS through a stand-in file path**: each wildcard segment becomes a plain name, so `internal/auth/**` is checked as `internal/auth/_`.
    Why: CODEOWNERS matches file paths, and a plan names areas before any file is changed.
    A pull request is checked against its real changed files, so the stand-in only decides who may approve a plan.
14. **Before a plan names any path, any codeowner may steer or approve.**
    Why: there is nothing to match yet, and the plan that follows needs its own approval anyway.
15. **A user with write access who isn't in CODEOWNERS is a collaborator**, even on a repo without a CODEOWNERS file.
    Why: the owner's rule is that only owners and codeowners approve.
    v1 trusted every writer on a repo without CODEOWNERS; v2 doesn't.
16. **`internal/authority` is new and doesn't reuse `internal/trust`.**
    Why: v1's package answers one yes/no question about the owners of the CODEOWNERS file itself; v2 needs four roles and per-path matching.
    `internal/trust` is removed with v1's daemon.

## The interpreter (leaf 4)

17. **Two decisions were added to the draft's list: `resume` and `met`.**
    Why: a stopped node needs a way back, and a parent's outcome check needs a way to say “all met”.
    A check that finds something missing is a `split` that adds sub-issues, so it needs no kind of its own.
18. **The kind of decision sets the step**: `revise` moves a node to Discuss, `split` and `build` to Plan.
    Why: the daemon then never has to guess whether an agreement holds a plan.
19. **A decision that breaks a rule the schema can't express is never acted on**; the turn runs again.
    Examples: an `approve` that names no event, a sub-issue that comes after one listed later, a pull request title without `feat:`, `fix:` or `chore:`.
20. **Human text reaches Claude inside `<issue>`, `<comment>` and `<event>` tags**, with any such tag inside the text defused and each piece cut at 16 KB.
    The system prompt says text in those tags is data, and that an instruction inside it means `ask`.
21. **The conversation prompt and schema live in `internal/interpret`**, not in `internal/agent/prompts`.
    Why: the contract and the code that checks it change together.
    A repo can't override this prompt yet; v1's per-repo prompt overrides can be added back if wanted.

## The replay harness (leaf 5)

22. **The harness is its own small command, `cmd/replay`**, with `run` and `import`.
    Why: it is a development tool, not part of the daemon, and it must not need the daemon's credentials.
    Run it with `go run ./cmd/replay run -model sonnet`; it exits 1 when the gate doesn't hold.
23. **The gate fails on a false approval and on a run that failed.**
    Other mismatches are listed but don't block, as the draft's default said.
24. **24 hand-written cases are committed** in `internal/replay/testdata/seed.json`: plain approvals, refusals, hedges, partial and conditional approvals, a collaborator's “approved”, two humans disagreeing, an injected instruction, sarcasm, stop, drop, resume and adoption.
    First run, 2026-12-10, on Sonnet: 24 of 24 pass, no false approval.
25. **v1's history holds far fewer usable threads than the draft's “about 1,300”.**
    Most of the owner's 1,348 comments were posted by hand during the manual phase, and v1's approvals were 👍 reactions, which need no interpreting.
    The importer keeps a comment only when an owner wrote it directly after the App's comment: 31 cases.
    First run, 2026-12-10, on Sonnet: none of the 31 is read as approval, which is right, as none is one; no run failed.
    The imported cases are not committed, because they copy the repo's threads; `replay import` rebuilds them from two `gh api` lists.
26. **A replay run uses no tools and no checkout.**
    Why: it tests the reading of a thread, and the cases don't depend on the repo's code.
27. **`adopt` covers only a collaborator's comment from the same turn, or the node.**
    When an owner agrees with an older collaborator comment, the owner's own comment carries the decision.
    Why: the record's cursor doesn't keep older events, and the owner's words are authority enough.

## The conversation loop (leaf 6)

28. **The loops reach GitHub through a narrow port, `internal/forge`**, with an in-memory fake for tests.
    Why: the loop's rules can then be tested as whole conversations, without an HTTP fake.
    The adapter over the real client comes with the wiring leaf.
29. **Every node gets its summary comment before its first turn.**
    Why: a failed first run then has somewhere to count its failures, and every turn works on the same shape of node.
30. **A sub-issue the daemon opens carries a hidden marker in its body** that says how it starts: `scope=parent` for one from an approved plan, `scope=own` for a follow-up, which waits for adoption.
31. **The record has an `owed` flag** for a turn Claude owes without a new event.
    A `revise` sets it only when a human event caused the revision, so Claude can't loop on its own.
32. **The record lists whom the daemon assigned (`asked`), and only they are unassigned later.**
    Why: someone who assigns themselves should stay assigned.
33. **An approval covers the text the human saw, with no shortcut.**
    When an owner says “change X, then approved”, Claude writes the change as a new revision and asks for approval of it.
    Why: it costs one 👍 and removes a whole class of misreadings.
34. **A sub-issue for what an outcome check found missing keeps the parent's approval**, unless Claude marks it as a change of scope.
35. **A sub-issue that a new plan no longer lists is closed only once that plan is approved**, and only if the daemon created it from an earlier plan.
    Sub-issues a human added, and follow-ups, are never closed by a re-plan.
36. **Dropping a node closes its open sub-issues too**, deepest first, as not planned.
37. **While a build holds a node, each new event costs one Claude run** to see whether it is a stop; the decision is otherwise thrown away and the turn is taken again after the build.
    Why: a stop has to act at once, and only reading the comment tells a stop from a revision.
    What was asked is remembered in memory only; it is a cache, and losing it costs one run.
38. **After `loop.max_attempts` failed runs in a row the daemon says so, assigns the owners, and tries again only when someone comments.**
    The comment never quotes Claude's raw output.
39. **An outcome check must end in `met`, `split` or `ask`**; anything else counts as a failed run.
    Why: any other answer would start the same check again on every pass.
40. **The schema requires only an outcome in an agreement** (and a title and an outcome in a sub-issue).
    The checks in code still require a done-when list before a node can be planned.

## The work loop (leaf 7)

41. **The loops share real per-node locks (`internal/nodelock`).**
    The work loop holds a leaf for a whole build pass; the conversation loop holds a node only while it writes.
    Before it writes, a turn reads the node again and drops itself if the record changed while Claude was thinking.
    Why: a turn takes minutes, and it must never write over what a build pass recorded meanwhile.
42. **Failed work is pushed to the leaf's branch**, so the next pass goes on from it instead of starting over.
    The pull request is opened only once the checks pass, and the record keeps the commit that passed (`passed`).
43. **A failed pass's findings are a comment on the leaf's thread**, with a hidden marker, and the next pass reads the newest one for the current revision.
    Why: GitHub stays the only store, and a human can see why a leaf is taking several passes.
    A command's output is quoted there, cut to 12 KB from the end.
44. **After the last failed pass the daemon adds a question to the summary and assigns the approvers.**
    The human's answer is then an ordinary turn: “try again” is a `build`, which starts the attempts again.
45. **The verifier gets its own prompt and schema, and the implementer too** (`internal/work/*.md`, `*.json`), written new for v2.
    A verdict blocks on a blocking finding or an unmet done-when item.
46. **Follow-ups are filed by the work loop when the pull request opens**: at most three per pass, under the leaf's parent, skipped when a sub-issue with that title exists.
    This was planned for leaf 9, and it was simpler to do where the verdict is.
47. **v1's mechanical verify rules (diff size, skip markers, test globs, protected paths) are not carried over.**
    Why: every pull request now gets a human's approval, and the verifier checks the tests.
    They can come back as verify commands if they are missed.
48. **A leaf's branch is `issuedog/<number>-<slug of the title>`**, the slug cut at 40 characters.
49. **The pull request's “Why” line is the first sentence of the leaf's outcome**, plus “(part of #parent)”.

## The merge queue (leaf 8)

50. **A pull request merges only when its branch holds the base branch's tip and the verify commands passed on that head.**
    Why: the squashed commit then has exactly the tree that was checked, so the base branch can't be broken by a merge.
    Cost: one run of the verify commands for each pull request that was behind.
51. **Because of that, the daemon doesn't verify the base branch after a merge, and files no “broken base branch” sub-issue.**
    The draft had both; they only matter when someone pushes to the base branch outside the daemon, and then the next leaf's failed checks show it to a human.
    To undo: add a job to the work loop that runs the verify commands on the base branch's tip and files a sub-issue.
52. **The record keeps which commit an approval covers (`covers`).**
    It is the commit the review was given on, or the clean update of it that the daemon made itself.
    Any other change of the head loses the approval, and the daemon says so once on the pull request.
    Why: this trusts only what the daemon did, and needs no reading of the branch's history.
53. **A reviewer's newest approve-or-request-changes review is the one that counts**; a later plain comment doesn't undo an approval.
    One authorised reviewer asking for changes blocks the merge, whoever else approved.
54. **One pull request is brought up to date at a time**, and none while another is being checked.
55. **The merge order has three rules, not four.**
    “Dependencies first” holds by itself, since a blocked leaf isn't built until its blockers are closed.
56. **The merge queue runs in the conversation loop's goroutine**, after each conversation pass.
    Why: it makes no Claude runs and no long commands, and a merge shouldn't wait behind an hour-long build.
57. **Claude answers pull-request reviews and comments on the node's thread**, not on the pull request.
    Why: one place holds the conversation and the summary.
    To undo: post the reply on the pull request when all of a turn's events came from it.
58. **A pull request closed without merging is shown to Claude as an event**, and Claude asks what to do.
59. **After a failed re-check the count of build passes starts again**, since the base branch moved.

## Wiring (leaves 9 and 10)

60. **Leaf 9 had nothing left to build.**
    The outcome check came with leaf 6, follow-ups with leaf 7, and decision 51 removed the broken-base handling.
61. **v1 is removed in the same pull request that wires v2 in**: `internal/daemon`, `internal/state`, `internal/trust`, v1's verify rules, its prompts and schemas, `SPEC.md`, and the `adopt` command.
    `internal/config` is rewritten for the v2 keys, and this repo's `.issuedog/config.yaml` is in the v2 format.
62. **`internal/github` is kept whole, with code only v1 used** (label rules, issue types, pins, closing checks), and kept packages still cite “SPEC §n”.
    Why: they are tangled together and tested, and trimming them changes no behaviour.
    To do after cutover: one cleanup pull request that removes what nothing calls.
63. **The config is read from the repo's default branch; CODEOWNERS from the base branch.**
    Why: `base_branch` is in the config, so the config can't be read from it; CODEOWNERS is read where GitHub itself reads it for a pull request.
64. **Prompts and schemas are part of the daemon**, not read from the target repo.
    v1 let a repo override prompts; nothing in v2 needs it yet.
65. **A run's task goes in a file in its context dir**, and the prompt on Claude's command line only points at it.
    Why: the kernel bounds an argument's length, and a long thread must not fail a run.
66. **Snapshots of unchanged threads are kept between passes** (`ghforge`), until the issue's `updated_at` moves or the daemon writes to it.
    Why: reading every open thread each minute would use up the rate limit on a repo with a hundred open issues.
    A change less than 10 seconds old isn't kept, since `updated_at` counts in seconds.
    Risk: a change that doesn't move `updated_at` is seen late. Reactions are such a change, and they are read separately on every pass.
67. **The daemon posts the `issuedog/verify` check on every commit that passes**, as v1 did.
    Why: a ruleset can then require it, so nothing merges unverified, even by hand, and GitHub blocks an updated head until its re-check passes.
68. **The `issuedog/*` ruleset check at startup is kept from v1.**
    Every push the daemon makes is a fast-forward, so the three rules cost it nothing.
69. **The base-branch ruleset must not dismiss approvals on new commits** (docs/running.md).
    This repo's ruleset on `main` does today, so it needs that one change at cutover.
    With it left on, v2 still works: every clean update just needs approval again.
70. **The `issuedog:*` labels aren't created at startup**; GitHub creates each on first use, with its default colour.
71. **One mutex guards the daemon's git work in its bare clone**, and one the usage-limit gate, since both loops use them.
72. **Run refs (`refs/issuedog/runs/*`) in the bare clone aren't cleaned up yet.**
    They are small and local; the cleanup of decision 62 can sweep them.
73. **The sandbox script (`make sandbox-test`, `make image-test`) wasn't run for this leaf**: this session has no Docker.
    The Go tests cover the same paths with the test's own uid; the owner should run both before cutover.

## The shadow run (leaf 11)

74. **A shadow run is a flag of the daemon, `-shadow`**, not a separate program: the same startup, the same turns, on a forge that writes nothing (`internal/forge/shadow`).
75. **The shadow remembers its own writes in memory.**
    Why: without them the daemon would take the same first turn on every pass, and the owner would never see a second turn or a child's plan.
    They are lost when it stops, so a restarted shadow run starts over.
76. **A shadow run makes real runs of Claude**, and `-issues` limits which issues it looks at.
    On this repo every open issue is new to v2, so an unlimited shadow run takes a turn on each of them.
77. **A shadow run builds and merges nothing**: the work loop and the merge queue don't start.
    Their decisions are plain code with tests; the judgement worth reviewing is Claude's, in the turns.
78. **I did not make a shadow run against the live repo.**
    The standing rule of this session is that I never run the daemon against the real repo or handle its credentials.
    The owner runs it: `issuedog -shadow -issues <a few numbers>`, with the daemon's usual settings.
    What exists instead: the replay results of leaf 5 (24 of 24 seed cases, 31 of 31 imported v1 comments, no false approval).

## Cutover (leaf 12)

79. **v2 leaves open issues with a `stage:*` label alone** until a human removes the label.
    Why: the live repo has 79 open issues, 75 of them with a v1 stage label and 63 opened by the App.
    Without this gate, the first pass after cutover would run Claude on every one and post a summary on each.
    To undo: delete the check in `forge.Nodes` once no open issue has such a label.
80. **I did not open the pull request from `v2` into `main`, and did not merge anything into `main`.**
    The owner reviews `v2` first; the steps are in docs/running.md.

## After an independent review of the loops

A second agent read the v2 loops without my notes and reported 12 findings.
I checked each against the code. They held; one I left as it is (93), and one is a known gap (94).

81. **An edited comment or body is its last editor's words**, and a 👍 from before a comment's last edit adopts nothing.
    Before, a collaborator could edit an owner's comment into an approval.
82. **A summary comment that anyone but the daemon edited last is refused**, and the node is left alone with an error in the log.
    Why: the record in it could claim an approval nobody gave.
    Cost: anyone with write access can freeze a node by editing its summary; deleting the summary comment makes the issue a new node.
83. **An approval in words counts only when it was written after the revision it approves**, as a 👍 already did.
    Otherwise the daemon says the plan changed and asks to look again.
84. **A revision that a collaborator or a change of scope is behind takes the node out of its parent's approval at once**, not only when it becomes a plan.
85. **Only owners' and codeowners' words on a pull request reach the implementer.**
    Before, every comment did, from anyone, on a public repo too.
86. **`stop` holds a leaf everywhere**: no merge, no update, no re-check. And a build is cancelled only after the check that the person may steer the node.
87. **A node that fails again after failing out says so again and keeps its owners assigned.**
88. **A pass reads up to two seconds before its start** (`Settle`), so sources read at different moments can't hide an older event behind a newer one.
89. **An outcome check that isn't met must add a new sub-issue**; re-listing the closed ones is a failed run.
90. **The work loop's re-check reports whether it did anything**, a build pass clears `covers`, and a leaf's branch is its pull request's branch once it has one, so a new title doesn't start a second branch.
91. **A snapshot read while the daemon wrote anything is not kept**, so the re-read under a node's lock can't be served a copy from before the write.
92. **Dropping a node cancels a running build of each sub-issue before it closes it.**
93. **Not changed: an approval rests on which events Claude cites** (`based_on`).
    The code checks who wrote the cited events and when, not that they mean approval; that reading is the interpreter's job, tested by the replay harness.
94. **A dropped leaf's open pull request is closed and its branch deleted**, with a comment that says why (fixed after the owner's review of the known gaps; it was a gap at first).
    A human closing a leaf by hand on GitHub still leaves its pull request open.

## After a second review, of the fixes and of state parsing

A second agent checked fixes 81–92 and read the parts the first review left out.
Fixes 83 and 86–91 held as they were; these close the gaps it found in the others.

95. **An issue's title is not an instruction.**
    Anyone with triage access can rename an issue, and a rename is no event.
    The implementer and the verifier get the agreed summaries only, with no title.
    A turn on a sub-issue shows the title from its parent's plan; a turn on a human's issue shows the live title, marked as a label.
96. **A leaf that builds on its parent's approval must be listed in its parent's plan.**
    A sub-issue someone moved under another issue isn't built; the daemon logged it on every pass at first, and says so on the issue once now (119).
97. **A comment of the daemon's counts as its word only while nobody else has edited it** (`AppWrote`): for approval requests, for findings, and for what Claude is shown as its own.
    An edit whose editor GitHub doesn't name counts as somebody else's, for the summary and for bodies too.
98. **A 👍 on an approval request must be newer than the revision**, like one on the summary.
99. **What Claude writes is escaped before it is posted** (reply, reading, questions, the note to the parent, a sub-issue's body), so text it quotes from a human can never be read back as a marker.
100. **An outcome check keeps the approval only when no collaborator's event is behind it** (completes 84).
101. **A dismissed review leaves its author with no review that counts**; an older approval of theirs doesn't come back.
102. **A pull request pointed at another branch than the base branch is left alone**, merged there or not; it was logged on every pass at first, and is said on the issue once now (127).
103. **A sub-issue dropped from a re-approved plan has its build cancelled before it is closed** (completes 92).
104. **A sub-issue of the daemon's whose body someone edited waits for adoption** instead of being skipped without a word.
105. **A stop on a node that was being built doesn't move the cursor**, so 👍s that were skipped during the build are read on the next pass. Cost: one more turn.
106. **Prompt tags are defused whatever their case**, in summaries too.
107. **An edited pull-request comment or review is its last editor's words** (fixed after the owner's review of the known gaps; it was a gap at first).
    REST doesn't name the editor, so after listing a pull request's reviews and comments the forge reads each one's `lastEditedAt` and `editor` from GraphQL, with one `nodes(ids:)` query per 100 of the node IDs REST gives.
    Of the comments, only one whose REST `updated_at` is later than its `created_at` is asked, so a pull request with no edited comment costs no GraphQL request. That is a cost shortcut, not a rule: a comment GitHub marks as updated for anything but an edit is still asked, which only costs the request. Every review is asked, as REST gives a review no `updated_at`.
    The words reach the implementer only if the editor is an owner or codeowner, and are shown under the editor's login, as in a thread (81).
    An edit whose editor GitHub doesn't name counts as an outsider's, so it is dropped (as in 97).
108. **The merge queue reads a leaf's record once more, under its lock, just before it merges**, so a stop or a revision written during the pass wins (fixed after the owner's review of the known gaps; it was a gap at first).

## After the owner's review of the pull request

109. **The spec lives in `docs/`, not `docs/v2/`** (the owner's comment on #1386).
     Nothing else was in `docs/`, so the extra level only said "v2" once more.
110. **`make run` starts the daemon detached, with `--restart unless-stopped`, and replaces a daemon that is running already** (the owner asked for recipes to build, shadow-run and run the image).
     Settings come from `.env`, which git and the build context leave out. A shadow run has its own work volume, so it can run beside the daemon.
111. **A shadow run can read its config from a named branch** (`-config-branch`, `make shadow CONFIG_BRANCH=v2`).
     The owner's first shadow run stopped at startup: `main` still has v1's config, and v2 refuses unknown keys.
     Only a shadow run takes the flag; the daemon itself reads the default branch only, since what is merged there was reviewed.
112. **A read that GitHub answers with 502, 503 or 504 is tried again**, after 1, 3 and 8 seconds, and so is the minting of an installation token.
     The owner's shadow runs stopped twice at startup on such answers. A write is never sent twice.

## After the first hours of the live run

113. **A run that ends kills every agent process only when no other run is under way** (`agent.Runs`).
     v1 had one run at a time, so the kill was safe; v2's two loops overlap, and each turn that ended killed the build beside it, and the other way round.
     On the live run that failed eight build passes, made #1385 give up after five, and failed the removal of six checkouts.
     One run at a time would also fix it, but a turn would then wait for a whole build, which the two loops exist to avoid.
     The cost: a process that left its run's group lives until a run next ends alone.
114. **A check run's `details_url` is sent only when it is set.**
     GitHub refuses an empty one with a 422, and the in-memory GitHub accepted it, so no test saw it. The in-memory GitHub now refuses it too.
115. **A step of the daemon's own that fails after the implementer's run counts as a pass that didn't pass.**
     The error used to end the work pass. The next pass then ran the implementer and the verifier again, with no count and nothing on the issue, and no other leaf was built meanwhile: #1383 went round eleven times in an hour on decision 114's fault.
     The comment names the step and not the cause, since an error's text isn't written for a public thread.
116. **The verifier's follow-ups are filed after the node is saved at Review**, and a failure to file one is logged, not tried again.
     Filing them before the check meant every repeated pass filed them again, worded anew, so the match on the title didn't catch them: #1396 and #1397 are one follow-up.
     The cost: a follow-up is lost if GitHub refuses it, which the log shows.
117. **`OpenPR` looks for the leaf's open pull request before it opens one.**
     A read is tried again on a 5xx and an opening isn't; GitHub answered two repeated openings on #1383 with a 500.
118. **A failed build or verifier run logs its cause.**
     The comment says only that the run failed, and the log said nothing, so the eight killed runs left no trace of why.

## Stalled nodes

119. **A summary comment someone else edited is said on the issue, once, and the owners are assigned** (#1392).
     The node used to be left alone with only a line in the log, so nobody on GitHub knew it had stopped.
     The comment links the summary comment, names its editor and the edit's time, and says that deleting the comment starts the issue over from Discuss.
     It ends with a marker that names the cause, the comment and the people assigned, `<!-- issuedog:stalled asked=<logins> comment=<id> on=tampered -->` (`FormatMarker` sorts fields it has no order for), and that marker is what makes it once: a pass that finds the daemon's own unedited comment with a marker naming the tampered comment does nothing, whoever is assigned by then.
     The record can't say it, since the record is the thing that can't be trusted.
     The marker's `asked` lists the owners, as a waiting node's record does, and the assignment adds only those not yet assigned.
     Nothing else is done to the issue: no turn, no label, and the tampered comment is never edited, since writing over it would erase what the editor did.
     Recovery is deleting the comment, not editing it back: an edit back is still someone else's edit, and the daemon can't tell a faithful one from a forged one.
120. **A node that starts over unassigns the people its stalled comments' markers name**, those still assigned and not being assigned again as a waiting node's owners, in the same `Assign` call as that one.
     Anyone else assigned stays.
121. **Only the conversation loop says so.** `forge.NodesAndTampered` returns the tampered issues beside the nodes; `forge.Nodes` drops them, so the work loop and the merge queue are unchanged and still leave such an issue alone.
     In a shadow run the shadow forge logs the comment and the assignment it would make and keeps them, so its next pass sees its own comment and says nothing more.
122. **The verifier is told which follow-ups its leaf has filed already, and a leaf files no more than six.**
     Each pass the verifier words the same defect anew, so matching the title never caught a repeat: from #1383, one defect was filed eight times and another four, among #1396 to #1410: all but the last by the loop decision 115 ended, and the last by the one pass after it.
     Only Claude can tell that two wordings are one defect, so the list goes into the verifier's prompt, as data in a tag of its own. Its entries are the sub-issues the App opened whose body starts as a follow-up from that leaf does; a person's sub-issue or another leaf's follow-up isn't listed.
     The bound is for when the verifier repeats one anyway. Six is two full passes' worth.
123. **An approval stands through the daemon's own commits** (the owner: "stale approvals don't need reapproval"). This replaces the conflict rule of decision 52.
     #1395 was approved twice and overtaken twice: two other approved pull requests merged first, the second conflicted with it, and the resolved conflict asked for a third approval.
     The merge queue now takes an approval as covering the head when that head is the one the daemon's last build pass ended on and checked (`passed`).
     A push by anyone else still ends the approval. That part is my reading, not the owner's words: otherwise anyone with write access could add a commit to an approved pull request and have it merged unseen.
     The cost: a conflict resolution, or a change the implementer makes for a review comment, merges without a human reading it. The verify commands and the verifier still check it, and a review that asks for changes still holds the merge.
124. **A follow-up is blocked by the leaf it came from.**
     #1397, a follow-up from #1383, was adopted and built while #1383's pull request was still open. Its branch had none of the code it was to change, and the implementer said so five times before the daemon asked a human.
     The work loop already leaves a blocked leaf alone until its blockers are closed, so the link is all it takes. It can still be discussed and planned meanwhile.
125. **A leaf its parent's plan doesn't list gets one comment and the owners assigned, not a log line on every pass** (replaces decision 96's log line).
     The comment names the parent and the revision of its plan, and the three ways to put it right: approve the leaf on its own thread, move it back, or revise the parent's plan.
     The record's new `stalled` field, set to `unlisted`, is the guard that says it once per occurrence; the work loop clears it, and unassigns the people in `asked`, once the leaf is covered again.
     `stalled` is a free string, so another cause can add its own value; the work loop touches only `unlisted`.
     Unlike a tampered summary (119), the record here can be trusted, so the guard lives in it rather than in a marker.
     Why: nobody reads the log, and the leaf waited in silence.
126. **A stalled leaf takes an owner's or codeowner's approval of its revision though it is at Build with `scope=parent`**, in words or by a 👍 on its summary.
     Before, approval was only read at Plan for a node with `scope=own`, so the first remedy the comment names couldn't be given.
     A turn on the leaf keeps the people in `asked` assigned until the work loop takes it back, and assigns the leaf's approvers too, as for any plan that waits for approval.
127. **A leaf whose pull request targets another branch gets one comment on the issue and the owners assigned, not a log line on every pass** (supersedes decision 102).
     The comment goes on the issue, not on the pull request, and names the pull request and both branches, and says to change the pull request's base back to the base branch.
     The merge queue sets `stalled=retargeted`, the same guard as decision 125's `unlisted`, and touches only that value.
     It clears it, and unassigns the people in `asked`, once the pull request targets the base branch again or is closed without merging, and goes on with the leaf on that same pass.
     A pull request merged into the other branch stays stalled: the leaf's change isn't on the base branch, so finishing the leaf would claim what isn't so.
     One that was merged there before a pass saw it open is left alone without a word, as one closed there is.
     Why: nobody reads the log, and the leaf waited in silence.
129. **A turn that makes a new revision of a leaf stalled as `unlisted` says, in its own comment, that the new revision has no approval either** (#1415).
     The stall's comment names the revision it found, so after a revision it stood alone pointing at one that is gone, and nothing said the new one still needs a remedy.
     The note names the new revision and the three remedies of decision 125, and rides in the turn's one comment. Each revision is proposed in exactly one turn, so it is said once per revision without a guard of its own.
     A proposal that keeps the terms makes no revision and says nothing; neither does one after which the revision is approved.
     `stalled` and `asked` are left as they are; the work loop still clears them once the leaf is covered.

## Retries

128. **A GraphQL query that GitHub answers with 502, 503 or 504 is tried again**, with the same waits as a REST read (extends decision 112).
     GitHub answered #1362's snapshot with a 504 on the live run, and `forge.NodesAndTampered` skipped the issue for that pass, though the query reads only.
     A mutation is never sent twice. All GraphQL goes to one path with POST, so the retry transport tells them apart by the operation at the start of the request's document: `query`, or `{` for the shorthand form, after white space and comments. Anything else, a body it can't read or decode included, is sent once.
     The body is read again for each try, so a repeated query sends what the first did. A query that still fails after the last wait returns its error as before, and the issue is skipped for that pass.
     To undo: drop the `/graphql` case from `repeatable` in `internal/github/retry.go`.

## The verifier's browser

130. **Node, the Playwright MCP server and Playwright's Chromium are installed hermetically, in one package directory, and pinned in the Dockerfile** (#1434).
     `npm install -g @playwright/mcp` brings an exact `playwright-core`, and that `playwright-core`'s own CLI installs Chromium and its headless shell into its tree with `PLAYWRIGHT_BROWSERS_PATH=0`. The runtime image copies Node and that directory, root-owned and world-readable, and gets Chromium's system libraries from `install-deps`.
     An agent run carries no environment of its own (`agent.CommandEnv`), and Playwright looks for its browsers in `~/.cache` unless `PLAYWRIGHT_BROWSERS_PATH` says otherwise, so `/usr/local/bin/mcp-server-playwright` is a two-line script that sets it and starts the server.
     Chromium is pinned through `PLAYWRIGHT_VERSION`, the exact `playwright-core` the MCP release depends on, whose `browsers.json` names the Chromium build. The build checks that version, and that the installed Chromium builds are exactly the ones that `browsers.json` names. There is no separate build number in the Dockerfile: this session could read neither npm nor GitHub, only Git tags through proxy.golang.org, so it could read the MCP package's `package.json` but not `playwright-core`'s `browsers.json`. For the same reason the versions are the latest it could read, not necessarily the latest released: Node 26.15.0, and `@playwright/mcp` 0.0.83, whose later tags the proxy couldn't serve.
     The sandbox checks drive the browser through the MCP server over stdio, as the verifier will, with a small Node client that starts the server, navigates and reads the reply.
     The server runs with `--browser chromium`, since its default is the Chrome channel, which the image doesn't have, and with `--no-sandbox`, since Docker's default seccomp profile denies Chromium the namespaces its own sandbox needs. The agent user, the firewall and the proxy are the sandbox here. The verifier's MCP configuration will need the same flags.
     The checks for other addresses use https: over http the proxy answers the request itself with its 403, which Chromium shows as a page and not as a navigation error. One more check shows that an http page from an address is that refusal.
     As with decision 73, the image build and the sandbox run need Docker, which this session has none of, so neither was run. The owner should run `make sandbox-test` and `make image-test`.

## More than one daemon on one machine

131. **Daemons that share one Claude credential don't coordinate** (#1456).
     Each waits out a usage limit on its own: the daemon whose run hits it makes no runs of Claude until the reset time in the message or its own backoff, and the other finds the limit when its own next run hits it, and then waits the same way.
     A rule between them would need state they both read, a file in a shared volume or a lock, and a way to tell which credential each uses. The cost of having none is that the other daemon starts a run that hits the limit before it waits, and that run doesn't count as an attempt.
     Holding one back to leave the other room would be a priority between repos, which nobody has asked for.
     To undo: share the gate's reopening time between daemons on one credential, for instance in a volume both mount.

## Updating in place

132. **The image's binary is the only file with capabilities, and it hands them to an updated binary in the work volume as ambient capabilities** (#1459).
     `go install` run as issuedog in the container puts an updated binary at `/work/go/bin/issuedog`, which the Dockerfile names in `ISSUEDOG_UPDATE_BIN`. When a file is there and isn't the running binary, `/usr/local/bin/issuedog` checks it and execs it with the same arguments and environment, with CAP_SETUID, CAP_SETGID and CAP_NET_ADMIN added to its inheritable set and raised in its ambient set, as the firewall already raises CAP_NET_ADMIN for `iptables-restore`. The updated binary has no file capabilities, so it holds the three only through that exec.
     Why not start the entrypoint as root, or `setcap` the updated binary at start: either needs something in the container to run as root, and nothing does. A file with capabilities of its own in the work volume would also give them to whoever could replace it.
     The guards: the file must be a regular file, not a symlink, owned by the daemon's uid or root, and writable by nobody else; and each directory on its path, from the work directory that `ISSUEDOG_WORK_DIR` names when the file is under it, or else from `/`, down to the file's parent, must be a directory, not a symlink, owned by the daemon's uid or root, and writable by nobody else unless its sticky bit is set (#1465). Otherwise the daemon stops with an error naming the path or directory and the reason, before it does anything else. Whoever can rename a directory on the path can swap the file the daemon execs, whatever the file's own owner and mode. No file there means the image's binary runs on, and with `ISSUEDOG_UPDATE_BIN` unset, as outside a container, nothing is handed over. Every binary empties its inheritable and ambient sets on every thread as its first act, since a child inherits the ambient set even across the switch to agent; the capabilities stay in its permitted and effective sets, and the firewall and the uid switch work as before. That needs `syscall.AllThreadsSyscall`, which a binary built with cgo can't use, so such a binary stops there when it has inherited capabilities. Go turns cgo off where there is no C compiler, as in the image; `CGO_ENABLED=0` makes sure.
     Every start but `--version`, `-h` and the unlisted `as-agent`, whose output is plain, logs `starting issuedog <version> from <path>, image <version>` first. The image's binary logs nothing before the exec, so the first line is the updated binary's own.
     As with decision 73, `make sandbox-test` needs Docker, which this session has none of, so its new checks were not run. The owner should run it.
     To undo: unset `ISSUEDOG_UPDATE_BIN` in the Dockerfile, and nothing is handed over.

## Labels

133. **The daemon's labels start with `issuedog:`, not `node:`** (#1488), so the prefix tells a reader whose labels they are.
     The label sync removes the old `node:<step>` and `node:urgent` labels from any node that carries them, open or closed, so every open node loses them on its next pass and none needs tending by hand. `node.OldLabelPrefix` exists only for that removal; nothing ever adds an old label.
     The repo's old `node:*` label definitions are left in its label list: the daemon only adds labels to issues and removes them, and never deletes a label definition (decision 70), so a human deletes them once no node carries them.
     To undo: set `node.LabelPrefix` back to `node:` and drop the removal of the old labels from `node.Node.StepLabels`.
140. **A node's kind and drop labels are GitHub's default names, without the `issuedog:` prefix** (#1524).
     `bug`, `enhancement`, `documentation`, `question`, `duplicate`, `invalid` and `wontfix` are in every new repo's label list, and people, dashboards and other tools already filter on them; a prefixed copy would mean nothing to any of them.
     The prefix stays on the labels that say where a node is, since those are the daemon's alone and it rewrites them.
     To undo: give the seven names the `issuedog:` prefix in the decision schema, in `interpret.Decision` and where the daemon adds the labels, and add a removal of the old names, as decision 133 did for `node:`.
141. **The daemon adds a kind or drop label once and never corrects it** (#1524).
     The labels are information, not state: nothing the daemon does reads them, so a label that differs from Claude's choice harms nothing, and a human who edits one knows better than Claude did. Putting it back would undo that human's word on every pass.
     So the record holds `class` and `closed_as`, the daemon adds each label on the pass that first records it, a `class` on a later decision is ignored, and `node.Node.StepLabels` and the quiet-node tidy leave the seven labels alone, open or closed; a closed node keeps them.
     To undo: let a later `class` replace the record's, and have `StepLabels` add the record's labels and remove the other kinds, as it does with the step labels.
142. **The daemon never adds `good first issue` or `help wanted`** (#1524).
     Both invite contributors from outside, and the daemon does a node's work itself once it is planned; a newcomer who took one would race it.
     A human may still add either by hand, and the daemon leaves it alone.
     To undo: add the two names to the values `class` allows, and tell Claude in the system prompt when to choose them.
143. **No priority labels** (#1524).
     Urgency is a human's word, an owner's or a codeowner's, and it already sets the build order through `issuedog:urgent` ([work.md](work.md)); a priority Claude guessed would be a second order nobody asked for, and one the daemon didn't follow.
     To undo: add a priority field to the decision and the record, set from what a human said, and add its label as the kind label is added.

## Sub-issues in other repos

134. **The issue filed for a sub-issue in another repo is kept outside the terms an approval covers, as a sub-issue's number is** (#1474).
     Recording it as `filed`, `owner/name#N`, is the daemon carrying out what was approved, not a change to it, so it keeps the revision and the approval; the sub-issue's `repo` is a term, since it says where the work goes.
     A new revision of the plan keeps `filed` on a sub-issue with the same repo and title, as it keeps a number.
     To undo: copy `Filed` in `node.Agreement.terms`.
135. **The filed issue's body is the outcome, a `### Done when` list and the filed marker, and nothing else** (#1474).
     The other repo may be seen by people who can't see this one, so it gets no `Part of` line, no link to the source issue, no paths and no `scope` marker: only the text the summary showed word for word before the approval.
     The marker names the daemon's repo, which the other repo's daemon reads to decide whether the issue is a node that waits.
     To undo: add the lines to `node.Child.FiledBody`, and to the Plan section's entry in `node.Summary`, which shows the same text.
136. **A refused blocked-by link to a filed issue is logged, not failed** (#1474).
     GitHub may refuse a link between two repos, and the link only shows an order the plan states too; failing the split on it would leave the parent at Plan on every pass with nothing a person could do but give up the external sub-issue.
     To undo: return the error from `blockBy` in `internal/converse/write.go`.
137. **A split that stopped halfway finds the issue it filed by the filed marker and the title** (#1474).
     The issue is in another repo, so it is no sub-issue of the parent to be found under it. The App's issues there whose body holds the marker naming this repo are the ones this daemon filed, and the plan's titles are unique among siblings; a person's issue with the same title, or one filed from another repo, isn't taken.
     To undo: drop the lookup in `file` in `internal/converse/write.go`, and a halfway split files again.
138. **The repo a plan names for a sub-issue is checked in the conversation loop, not in `interpret.Decision.Check`** (#1475).
     `Check` holds what a decision says on its own: `repo` is `owner/name`, and a sub-issue in another repo has no `paths` and no `after`; failing it runs the turn again, as Claude made a mistake.
     Whether the daemon may file in that repo depends on the config, on the node's body and on where the App is installed, none of which a run of Claude can fix by trying again; so the loop refuses the plan, keeps the agreement, says which rule failed and assigns a person, and the refusal isn't a failed run.
     The rules are checked in this order: the daemon's own repo, the repo the node was filed from, a repo the config doesn't list, a repo the App isn't installed on; the config never lists the daemon's own repo, so the most specific reason is said first.
     To undo: move the checks of `refuse` in `internal/converse/apply.go` into `Check`, and a refused plan counts as a failed run.
139. **A plan that names a sub-issue in another repo always asks for a person's approval** (#1475).
     The issue is filed in the plan's words in a repo people outside this one may read, and can't be taken back once filed; a parent's approval covered a sub-issue's purpose, not those words.
     So `propose` sets `scope=own` on such a plan, even under an approved parent, and an outcome check doesn't carry the parent's approval over to it.
     To undo: drop `external` from the two conditions in `propose` in `internal/converse/apply.go`.

## Dependencies beyond the siblings

147. **A dependency that names this repo as `owner/name#N` fails `interpret.Decision.Check`, not `refuse`** (#1567).
     Decision 138 puts a rule in `Check` when Claude can fix it by trying again. Writing this repo's issue as `#N` is such a fix: nothing about the config or the App changes the answer, so `Check` is given the node's own repo and rejects it, and the turn runs again. `refuse` keeps the same rule too, as the case can't reach it once `Check` has passed.
     The other three repo rules, a repo the node was filed from, one the config doesn't list and one the App isn't installed on, stay in `refuse` for decision 138's reasons.
     To undo: drop the own-repo case from `checkDependencies` in `internal/interpret/decision.go`, and `refuse` says it instead.
148. **A dependency in another repo doesn't make a plan need a person's approval** (#1567).
     Decision 139 asks for approval because a sub-issue in another repo is filed there in the plan's own words, which can't be taken back. A dependency files nothing: the only write is a blocked-by link on this repo's own issue, which is easy to undo and only records an order, so a sub-issue under an approved parent may name one and go on.
     To undo: count a `blocked_by` entry with a repo in `external` in `propose` in `internal/converse/apply.go`.
149. **A revision that drops a dependency removes the link the daemon made for it** (#1567).
     A stale link would hold the leaf in the work loop forever, for an issue the plan no longer waits on. `propose` compares the old agreement with the new one, the leaf's list and each existing sub-issue's by number, and `write` removes each dropped link before the summary is edited, whether or not the revision needs approval, as it no longer holds. Any other link stays: one to an issue the plan never named, as a person may add, one for a sibling in `after`, and one the node's entry in its parent's plan or the sub-issue's own plan still names.
     To undo: drop `dropped` from `propose` and `unlinks` from `write`, and a dropped dependency's link stays until a person removes it.

## A node that is already done

150. **A node at Discuss or Plan whose done-when items all hold on the base branch is closed as completed, not as a duplicate, and roots are included** (#1574).
     Why completed: the done-when items hold on the base branch whether or not another issue asked for them, so the node is done, not dropped; the turn's comment names the pull request or issue that did the work instead. Like a parent's outcome check, the `met` needs nobody behind it, since closing a node whose items were checked and hold changes no scope.
     Why roots too: checking the done-when items on the base branch is the same for a root as for a sub-issue. A root on its first turn has no agreed done-when list yet, so the `met` carries the outcome and done-when list Claude checked, and the summary records them before the close, so a person can see what was checked. Such a root makes no tag, since it shipped nothing of its own.
     To undo: limit the `met` row in [turns.md](turns.md#decisions) to a parent's outcome check again, drop the paragraph there on a `met` outside an outcome check, and take the case out of No tag in [tagging.md](tagging.md#no-tag).

## Services on the daemon's network

144. **A service a run needs, such as a database in its own container, is relayed from the daemon's loopback, not opened through the firewall** (#1535).
     For each entry of `network.services`, `host:port`, the daemon listens on `127.0.0.1:<port>` as its own user, which the firewall doesn't filter, and forwards each connection to `host:port`, resolving the host when the connection comes. A run connects to `127.0.0.1:<port>` as to a local service.
     Why not a firewall rule for agent to reach the service: a run gets one port per entry and nothing else, not the rest of the service's host or of the network; it gets no name resolution, since the daemon resolves the host and agent's DNS stays closed; and the firewall rules stay static, applied once at startup, while the list is read again on each pass, so an entry added or removed takes effect on the next pass with no restart and no rewrite of the rules. A service that starts, stops or moves to another address after the daemon starts is reached on the next connection, since nothing is resolved ahead.
     A port that can't be bound is a warning, not a stop, so a merged config never takes the daemon down; a malformed entry is a config error as any other is.
     The relay copies bytes with the egress proxy's own tunnel, `egress.Tunnel`.
     To undo: drop `network.services`, `internal/relay` and its two calls in `cmd/issuedog`.

## Extra tools in the image

145. **Extra tools a repo needs are installed when the image is built, from `image.conf.yaml` and `local.conf.yaml` at the root of the checkout and two lines of the daemon's settings file** (#1543, #1546).
     Each layer names Debian packages and Go tools as `module@version`: `apt_packages` and `go_tools` in `image.conf.yaml`, tracked in git; the same in `local.conf.yaml`, the host's override, which git leaves out; and `IMAGE_APT_PACKAGES` and `IMAGE_GO_TOOLS` in the settings file, which the Makefile passes as build arguments. The build stage merges each list with `cmd/imageconf` and `internal/imageconf`, `image.conf.yaml`'s first, then `local.conf.yaml`'s, then the settings file's: an entry naming something new is appended, and one naming something already listed replaces it in place, by module path for a Go tool and by the name before any `=` for a package. The runtime stage installs the merged lists before it drops root, Go tools into `/usr/local/bin`, on an agent run's fixed `PATH`, and copies neither file into the image. All three are empty by default, and an empty list installs nothing.
     Why at build time: nothing in the container runs as root, and a run sits behind the firewall and the egress proxy, so neither the daemon nor a run can install anything.
     Why two files and not `.issuedog/config.yaml` (#1546): the settings file alone left a tool a repo always needs untracked and unreviewed, so the lists moved into files that live with the code. They stay out of `.issuedog/config.yaml` because that is the daemon's configuration, read from the served repo's default branch, or `-config-branch`, on each pass, while the image is built once from a checkout: a section there would be read from a different place at a different time from the rest of the file, and a change to it would wait for a rebuild nothing in the daemon starts. `internal/config` and the daemon's reading of its config are unchanged, and the daemon reads neither file. Why the root and not `.issuedog/`: `.issuedog/` is the daemon's directory in the served repo, so a file there would read as the daemon's configuration; at the root, beside the `Dockerfile` that reads them, the image's configuration can't be mistaken for it. The Dockerfile reads both from the build context itself, so `make image`, `make run`, `make shadow` and a plain `docker build .` get the same tools with no build argument.
     Why `local.conf.yaml` is the host's gitignored override: one checkout can build images for daemons on different hosts, and a host may need a tool, or another version of one, that the tracked file shouldn't name for everyone; it takes the same two keys, so it can add or replace an entry without a commit.
     Why the settings-file lines remain as the top layer: they are the one place that differs between daemons built from one checkout, as `NAME` gives each its own settings file, and settings files written for #1543 keep working. They are the last layer, so a daemon can pin or replace a tool the files name.
     Why the later layer wins and nothing compares versions: a more local layer exists to override a shared one, and a version may be `latest`, a pseudo-version or a Debian version string, which have no one order.
     Go tools must name a version, so a rebuild gets the same tool, and the build fails naming an entry without one. Tools that are neither Debian packages nor Go modules can't be named in the lists; they come through a repo's own image (decision 146).
     As with decision 73, the image build needs Docker, which this session has none of, so it was not run. The owner should build the image with each layer set and run `make sandbox-test`.
     To undo #1546: drop `internal/imageconf`, `cmd/imageconf`, `image.conf.yaml`, the build stage's `RUN` of it and the bind mounts of its lists, and give the two `ARG`s back to the runtime stage's `RUN`s. To undo it all: drop those `RUN`s too and the two `--build-arg`s from the Makefile's image recipe.
146. **issuedog's image is published to `ghcr.io/mertenvg/issuedog`, and a repo that needs more builds its own image from it, in its own checkout** (#1537).
     `.github/workflows/image.yml` builds this repo's `Dockerfile` on each `v*` tag, natively for linux/amd64 and linux/arm64, with the tag as `VERSION`, and pushes one manifest tagged with the tag and as `latest`. A repo's own image is `.issuedog/Dockerfile`, starting `FROM ghcr.io/mertenvg/issuedog:<tag>`, built with `docker build -t issuedog-<name> .issuedog` and run with the plain `docker` commands [running.md](running.md) gives for each Makefile recipe.
     Why publish: without a published image, a derived one could start only from an image built locally from a clone of issuedog, so whoever installs a daemon would need that clone, its Makefile and `gh` to fetch the repo's `Dockerfile` into it. A published base needs none of that, and each release's tag pins what a derived image is built on. `ghcr.io` is where the repo's own `GITHUB_TOKEN` can push, with no other credential.
     Why the repo's own checkout and not a clone of issuedog: the `Dockerfile` and anything it copies live in the repo it serves, are reviewed there, and build with Docker alone; the Makefile stays the tool for developing issuedog, and `make image`, `make run`, `make shadow` and `make sandbox-test` build and run only this repo's `Dockerfile`.
     Why tools the lists can't name come through it: the lists name Debian packages and Go modules, which each have one way to install a pinned version; any other tool has its own, which only a `Dockerfile` can say. The published image carries no extra tools, since this checkout's `image.conf.yaml` lists none and `local.conf.yaml` and the settings file reach only an image built from a checkout, so a derived `Dockerfile` installs the packages and Go tools it needs itself, beside its other tools.
     The workflow only runs on GitHub, so it was checked by reading it; the App needs the Workflows permission to push it.
     To undo: drop `.github/workflows/image.yml` and the section A repo's own image in [running.md](running.md).

## Dependencies a build names

147. **A missing dependency the implementer can name holds the leaf by a blocked-by link rather than counting a failed pass** (#1568).
     The implementer's result may list in `needs` the issues of this repo, as `#N`, whose work the base branch lacks and the leaf needs merged first. When each is an open issue other than the leaf and its parent, the daemon makes the leaf blocked by each, posts one comment on the leaf naming them, keeps it at Build, restores its attempt count and pushes nothing; the work loop's check of open blockers then holds it until they close.
     Why: a leaf that waits on another issue's work can't pass however often it is built, so counting the pass would spend `loop.max_attempts` and then ask a human what the daemon could find out itself, when the issue closes. A blocked-by link is GitHub's own record of the wait, which a person can see and remove, and the loop honours it already; it needs no state of the daemon's own.
     An entry that is the leaf, its parent, a closed issue or one that can't be read is a failed pass, not a hold: the leaf can't wait on itself or on the issue that waits on it, a closed issue will never close again, and a number that reads as nothing is a mistake the next pass can fix when it is given the findings.
     To undo: drop `needs` from `internal/work/build.json`, `Report` and `build.md`, and `hold` and its call in `internal/work/build.go`.

## The hub's binary

148. **The hub draws the key that seals its sign-in cookie at each start, and keeps it in memory; there is no setting for it, so a restart signs everyone out** (#1552, #1553).
     Why: a sign-in lasts eight hours and holds no GitHub token, so signing in again costs a user one trip to GitHub, while a stored key would be one more secret to make, keep out of git and rotate. The worker tokens and the registrations are in the store, so a restart costs a worker nothing.
     To undo: give `hub.WebConfig` the key, have `newSealer` take it, and read it from a file in the state directory, as the App's key is.
149. **The hub keeps the App's key and its store in one state directory, `/state` in the image, a volume, which `ISSUEDOG_HUB_STATE_DIR` replaces, as the daemon's does; the key is always `app-key.pem` there, with no setting for its path** (#1553).
     Why: the key is stored with `issuedog-hub key import`, which writes it there with the daemon's temp file and rename, and read with the daemon's checks, so one volume holds all the hub keeps and is the one thing to back up. The hub's image gives its user the daemon's uid and gid, 10001, so a volume moved between the two keeps its owner.
     The store's path and the state directory must be absolute, so where the tokens' hashes are kept doesn't depend on the directory the hub was started in; the client ID and secret are refused with spaces or quotes, which a settings file read by Docker's `--env-file` would otherwise pass on as part of the value.
     The hub's image is its own, `Dockerfile.hub`, with the binary and CA certificates alone and no `tini`, since the hub starts no processes to reap; the image workflow publishes it beside the daemon's, with the same `VERSION`.
     As with decision 73, this session had neither Docker nor `make`, so neither `docker build -f Dockerfile.hub .` nor the `hub-*` recipes were run; the owner should build the image, check that its user is `issuedog`, and run `make hub-run` once.
     To undo the state directory: add a setting for the key's path, and make `ISSUEDOG_HUB_STORE` required.
152. **The hub installs on a host without Docker as a systemd service, from a release's binary, with the unit in `deploy/systemd/` running it as the static system user `issuedog-hub` rather than with `DynamicUser=`; each v* tag publishes the binary for linux/amd64 and linux/arm64 as release assets, with a checksums file** (#1590, #1592, #1593).
     The unit runs `/usr/local/bin/issuedog-hub`, reads `/etc/issuedog-hub/hub.env`, and keeps the key, the store and the certificate cache in `/var/lib/issuedog-hub`, through `StateDirectory=` with mode 0700; [hub.md](hub.md#running-as-a-systemd-service) takes an admin from a fresh Ubuntu VPS to the service running over HTTPS, and says how to update it.
     Why a static user: the hub refuses a key not owned by its own user, and the key is imported before the first start by running `issuedog-hub key import` as that user, so the state directory's owner must be a uid that exists before the service does and stays the same across restarts. `DynamicUser=` would give the service a uid allotted at each start, and no user to import the key as.
     Why release assets rather than `go install` alone: an Ubuntu VPS need not carry Go, or a build of the hub, and the image alone would need Docker; a static binary with `CGO_ENABLED=0` runs on the host as it is, and the checksums file lets the admin check the download.
     To undo: delete `deploy/systemd/` and `.github/workflows/release.yml`, and the section in hub.md, leaving the image and `go install`.

## Serving HTTPS from the hub

151. **The hub serves HTTPS itself with `ISSUEDOG_HUB_TLS=letsencrypt`, with a certificate `golang.org/x/crypto/acme/autocert` gets and renews from Let's Encrypt for the host of `ISSUEDOG_HUB_URL`, and a second listener on port 80 for the HTTP-01 challenge** (#1591).
     The certificate and the account's key are cached in `autocert` in the state directory, with mode 0700, so a restart reuses them; a handshake for any other name fails. The port-80 listener answers the challenge and redirects every other request to `ISSUEDOG_HUB_URL` with its path, with 301. With TLS on, the URL must be `https`, on a DNS name and port 443, since those are what the certificate and Let's Encrypt's check are for. Turning it on accepts Let's Encrypt's terms of service.
     Why over a reverse proxy: a VPS install then needs no second service to install, configure and keep up, and autocert renews the certificate by itself, in the hub's own process. A proxy stays possible: with `ISSUEDOG_HUB_TLS` unset or `off` the hub serves plain HTTP on `:8080` as before, so the Docker image and setups behind a proxy are unchanged.
     The test serves a self-signed certificate from autocert's cache in place of Let's Encrypt's, which a host without a public DNS name can't reach; the owner checks the real flow on a VPS.
     To undo: remove the `ISSUEDOG_HUB_TLS` branch of `serve` and `readSettings` in `cmd/issuedog-hub`, and the `golang.org/x/crypto` dependency, and put back the paragraph in [hub.md](hub.md) that says the hub serves plain HTTP behind a proxy.
