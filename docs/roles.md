# Roles

An issue's assignee is whoever has to act next.
When Claude needs a human, the daemon assigns that person.
When Claude takes the work back, the daemon unassigns them.
With no human assigned, Claude is working on the node.
The daemon unassigns only people it assigned itself, so someone who assigns themselves stays assigned.

## Who is who

- **Owner.**
  A user whose role on the repo is admin.
- **Codeowner.**
  A user that the base branch's CODEOWNERS file names, directly or through a team, and who has write access.
- **Collaborator.**
  Any other user with triage access or more.
- **Outsider.**
  Anyone else, and every bot.
  The daemon doesn't show an outsider's comments to Claude, and nothing an outsider does counts.
- **Claude.**
  The daemon's own App account.
  Its comments are context, never input.
  An issue the App filed here from another repo is a node that waits for adoption when the config's `repos` list names the repo it came from, and is left alone like an outsider's when it doesn't ([nodes.md](nodes.md)).

Roles are read from GitHub and from the base branch on every pass, never from the thread.

| Role | Can comment | Can approve | Gets assigned when |
|---|---|---|---|
| Owner | Yes | Anything | A decision only an owner can make, or an approval no codeowner can give |
| Codeowner | Yes | Nodes and pull requests that touch their CODEOWNERS paths | A node touching their paths needs their input or approval |
| Collaborator | Yes | Nothing; their input counts once an owner or codeowner adopts it | Never assigned by the daemon |
| Claude | Yes | Nothing | Never; it works whatever has no human assigned |

## Approval

- A plan names the paths it expects to touch.
  A codeowner can approve the plan when CODEOWNERS gives them at least one of those paths.
- A node touching several CODEOWNERS areas can be approved by any matching codeowner or by an owner.
- An approval is one of three things:
  - a 👍 on the node's summary comment;
  - a 👍 on the comment in which Claude asks for the approval;
  - a follow-up comment that Claude reads as approval.
- An approval covers one revision of the agreement.
  A 👍 counts only when it was given after that revision was written.
- A pull request is approved by an approving review on GitHub, as [merging.md](merging.md) describes.
- An approval from someone who may not give it becomes input, not approval.
- A plan that names a sub-issue in another repo is always approved on its own node, never by a parent's approval.
  An owner approves it, or a codeowner matching the plan's paths, as any plan of the node.
  The approval covers the text that will be filed there, which the summary shows word for word.

## Adoption

- A 👍 from an owner or a codeowner on a collaborator's comment makes that comment their own decision.
- A follow-up comment that plainly agrees with a collaborator's comment adopts it too.
- A 👍 from an owner or a codeowner on the body of a waiting node adopts the node, so planning can start.

## Whom the daemon assigns

- For a question, the person who has to answer it.
  That is the owner or codeowner whose comment raised it, or else the node's author if they hold one of those roles, or else the repo's owners.
- For an approval, the matching codeowners, or the owners when no codeowner matches.
- When two humans disagree, the owners.
  Claude sets out both positions and doesn't pick a side.

## Questions

GitHub folds the middle of long threads.
An open question is therefore always repeated in Claude's newest comment on the node.
