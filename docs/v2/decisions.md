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
