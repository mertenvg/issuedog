# Planning

Planning a node does one of two things.
If the work holds more than one releasable part, the plan splits it into sub-issues, one per part.
If the work is already the smallest part that can be verified and released on its own without degrading the product, the node becomes a leaf.

## The plan of a parent

- The plan lists the sub-issues in the order they should merge.
- Each sub-issue has a title, an outcome, a done-when list and the paths it expects to touch.
- A sub-issue that needs another one merged first names it.
  The daemon records that as a blocked-by link on GitHub.
- A sub-issue may also name issues beyond its siblings that it depends on, as [Dependencies beyond the siblings](#dependencies-beyond-the-siblings) says.
- Every sub-issue must leave the base branch releasable when it merges on its own, given the ones it names are merged.
- The plan says how the parent's own outcome will be checked once all sub-issues are merged.

## The plan of a leaf

- The plan gives the approach in a few sentences and the paths it expects to touch.
- The done-when list names the checks the verifier will make, beyond the verify commands.
- The plan names the pull request's title, which starts with `feat:`, `fix:` or `chore:`.
- The plan may name the issues it depends on, as [Dependencies beyond the siblings](#dependencies-beyond-the-siblings) says.

## Carrying out an approved split

1. The daemon creates each sub-issue with a body written by Claude: the outcome, the done-when list and a link to the parent.
2. It links each one to the parent as a sub-issue, and adds the blocked-by links.
3. It writes the sub-issues' numbers into the parent's summary and moves the parent to Build.

Each sub-issue then starts at Discuss with its own summary comment.
Its first turn usually goes straight to a plan, because the parent's plan already says what it is for.
The body ends with a hidden marker, `<!-- issuedog:child scope=parent -->`, which tells the sub-issue's first turn how it starts.
A sub-issue's record starts with `scope=parent`, so its plan needs no approval of its own unless [turns.md](turns.md) says it does.

If the daemon stops halfway through a split, the next pass finds the sub-issues already created by their title and parent, and creates only the missing ones.

### A sub-issue in another repo

A sub-issue in the plan may carry `repo`, another repo as `owner/name`, when its work belongs there.
Such a sub-issue has a title, an outcome and a done-when list only.
A decision whose `repo` isn't `owner/name`, or whose sub-issue in another repo has `paths` or `after`, fails its check like any decision that doesn't hold together.
A sibling in the node's own repo may name it in `after`.

Before the plan is taken, the daemon refuses it when a sub-issue's `repo` is one of these:

- the daemon's own repo;
- the repo named by the filed marker on the node's own body, which the node was filed from;
- a repo the config's `repos` doesn't list;
- a repo the App isn't installed on.

A refused plan isn't taken: the summary keeps its agreement and revision.
The turn's comment says which rule failed and names the repo, and the daemon assigns the people it would assign for a question.
A refusal isn't a failed run.
A plan that names another repo always needs a person's approval, as [turns.md](turns.md) says under What a revision needs.

A sub-issue whose `repo` names another repo, as `owner/name`, is filed there as an issue of that repo, not as a sub-issue of the parent.
Its title is the sub-issue's title.
Its body is the sub-issue's outcome, a `### Done when` list and the filed marker, `<!-- issuedog:filed from=owner/name -->`, naming the daemon's own repo, and nothing else.
It has no `Part of` line, no link to the source issue, no paths and no `scope` marker, so nothing of this repo shows in the other one but what the plan's approval covered.
The parent's summary shows that text word for word until it is filed, and the issue's `owner/name#N` once it is.
The daemon records the issue as `filed`, `owner/name#N`, on the sub-issue in the parent's agreement, which keeps the revision and its approval.
Before filing, the daemon lists the issues the App filed in that repo whose body holds the filed marker naming this repo, and takes one with the same title as filed already.
That way a split that stopped halfway files nothing twice.
After filing, each local sibling whose `after` names the external sub-issue is made blocked by the filed issue.
GitHub may refuse a link between two repos; a refusal is logged as a warning and the split goes on.

## Dependencies beyond the siblings

A leaf's plan, and each sub-issue in this repo of a parent's plan, may carry `blocked_by`: the issues its work depends on that aren't its siblings.
Each is `#N` for an issue of this repo, or `owner/name#N` for one of another repo.
A sibling stays in `after`, by its title; a parent's own agreement and a sub-issue in another repo carry no `blocked_by`.
A decision fails its check, like any that doesn't hold together, when an entry is neither form, when a sub-issue in another repo carries one, when a `revise` carries one, or when an entry names this repo as `owner/name#N`, which is written `#N`.

The dependencies are terms the approval covers: a revision that adds, changes or drops one is a new revision.
The summary's Plan section shows a leaf's as a `Blocked by:` line after the pull request's title, and a sub-issue's as `_(blocked by …)_` after its `_(after …)_`; each `owner/name#N` links to its issue.

Before the plan is taken, the daemon refuses it, as it refuses a sub-issue in another repo, when an `owner/name#N` entry names one of these repos:

- the daemon's own repo;
- the repo the node was filed from;
- a repo the config's `repos` doesn't list;
- a repo the App isn't installed on.

It refuses an entry `#N` that names the issue it is on, too, as GitHub won't make an issue block itself.
The comment names the dependency and the rule it fails.
A dependency in another repo doesn't make the plan need a person's approval: nothing is filed there, and only the link on this repo's issue is written.

When a leaf's plan is taken, as it moves to Build, the daemon makes the leaf blocked by each issue its plan names.
When a split is carried out, it makes each sub-issue in this repo blocked by each issue its entry names, right after the links for its `after`.
A link that exists already is no error, so taking the plan again writes nothing new.
GitHub may refuse a link to an issue of another repo; that is logged as a warning and the write goes on, as for a filed issue, and the work loop still holds the leaf (see [work.md](work.md), Which leaf is next).
An entry `#N` GitHub can't link, as one naming an issue that doesn't exist, fails the write as any write error does.

A revision that drops a dependency, from a leaf's plan or from a sub-issue that exists already, removes the link the daemon made for it before the summary is edited, whether or not the revision needs approval.
Other links stay: one to an issue the plan never named, as a person may add, one for a sibling in `after`, and one the node's entry in its parent's plan, or the sub-issue's own plan, still names.

## Changing a plan later

- A revision to a parent's plan may add, change or drop sub-issues.
  It needs approval again, as a change of scope.
- A dropped sub-issue that isn't closed yet is closed as not planned, with a note that names the revision.
- A sub-issue that is already merged is never undone by a revision.
  Undoing it is new work, planned as a new sub-issue.
- A revision to a leaf that is being built waits until the build pass ends.

## Sub-issues a human adds

A human may add a sub-issue to a node by hand.
If its author is an owner or a codeowner, it starts like any node, with `scope=own`.
Otherwise it waits for adoption, as [nodes.md](nodes.md) describes.
The parent's summary lists it on the parent's next turn.
