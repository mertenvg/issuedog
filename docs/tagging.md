# Tagging

With `tags: semver` in `.issuedog/config.yaml` ([config.md](config.md)), the daemon tags the base branch with a semantic version when a root completes.
A repo without the key is tagged never.

## When

- A root leaf completes when its pull request merges into the base branch, whoever merged it.
  Once the merge queue has closed the leaf and deleted its branch ([merging.md](merging.md#after-the-merge)), it tags the base branch's tip.
- A root parent completes when its outcome check finds every done-when item met ([turns.md](turns.md#decisions)).
  Once the conversation loop has closed the parent as done, it tags the base branch's tip.
  Only a root parent's outcome check tags; a root closed at Discuss or Plan as already done ([turns.md](turns.md#decisions)) doesn't.
- A sub-issue's merge, or a sub-issue parent's close, makes no tag; only a root's does.

## The version

The daemon syncs its clone, with the repo's `v*` tags, and reads the base branch's tip.
The new version is the latest `v*` tag reachable from the tip, bumped by the squash commits since it:

- the minor goes up, and the patch to 0, when any of their subjects starts `feat:`;
- otherwise the patch goes up, whether the subjects start `fix:`, `chore:` or anything else.

The latest tag is the highest version among the reachable tags named `vMAJOR.MINOR.PATCH`; a `v*` tag of another form, such as `v1.0.0-rc1`, is ignored.
With no such tag reachable, the base is v0.0.0 and every commit on the tip counts, so the first tag is v0.1.0 or v0.0.1.
The daemon never moves the major; an owner moves it by pushing a tag such as `v1.0.0` by hand, and the daemon counts on from there.

The tag is a lightweight tag `vMAJOR.MINOR.PATCH` on the tip, created as the App.

## No tag

The daemon creates no tag, and says nothing, when:

- the tip already carries a `v*` tag;
- no commit lies between the latest tag and the tip;
- the completed node is a sub-issue;
- the root was dropped, or closed by a person;
- the root was closed as already done, since it shipped nothing of its own;
- the config has no `tags` key.

## What it posts

After it creates a tag, the daemon posts one comment on the root's thread that names the base branch, the tip and the tag.
A tag or comment that fails is logged and said in one comment on the root's thread.
It doesn't undo the close: a leaf stays closed and its branch deleted, and a parent stays closed as done.
