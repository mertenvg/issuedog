package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// storyBlocks returns the pick's blocks count for story (SPEC §8.1): how
// many open children of its parent's approved plan depend on it, directly
// or through other open children, each counted once. It reads the plan's
// graph, each item's DependsOn, not GitHub's blocked-by links: childrenLink
// writes those links from the same graph, so they say no more, and reading
// them would cost a request for each child, while the plan is in the
// parent's snapshot already. A child is the open snapshot whose parent is
// the story's, mapped to its item by its origin marker (state.Origin),
// whose Plan is the parent. A closed child, or one no snapshot holds, is
// neither counted nor walked through, so an item that depends only on it
// isn't counted. A story with no parent in this repo, or whose parent no
// snapshot holds, is closed, as storyOf guards too, or has no approved
// plan, counts 0, and so does one whose
// parent's plan data doesn't read back, which is logged at debug, as the
// pick goes on without it. It reads the parent's dirty content as the
// pick does (Runs.pickCandidate), and each child's, kept from step 1
// (Applier.Dirty), so it costs no request: a failure to read that is an
// error.
func (d *Daemon) storyBlocks(ctx context.Context, story *github.Snapshot) (int, error) {
	if story.Parent == 0 || story.ParentRepo != "" {
		return 0, nil
	}
	parent := d.snaps[story.Parent]
	if parent == nil || parent.Closed {
		return 0, nil
	}
	a := d.Step.Applier
	var parentDirt Dirt
	var dirtErr error
	read := false
	dirty := func(id int64) bool {
		if !read {
			read = true
			parentDirt, dirtErr = a.Dirty(ctx, parent, d.Step.Trust)
		}
		return parentDirt.Has(id)
	}
	_, plan, ok, err := approvedPlanData(parent, a.AppSlug, dirty)
	switch {
	case dirtErr != nil:
		return 0, fmt.Errorf("read #%d's parent #%d: %w", story.Number, parent.Number, dirtErr)
	case err != nil:
		logr.Debugf("%s/%s#%d blocks no story by its plan, as its parent's plan doesn't read back: %v", a.Owner, a.Repo, story.Number, err)
		return 0, nil
	case !ok:
		return 0, nil
	}
	// item returns the ID of the item of parent's plan that s is the child
	// of, deriving s with no dirt first, as storyWorkedBy does, and with
	// its dirt only when that finds one.
	item := func(s *github.Snapshot) (string, error) {
		of := func(is state.Issue) string {
			if is.Origin.Plan != parent.Number {
				return ""
			}
			return is.Origin.Item
		}
		if of(state.Derive(s, a.AppSlug, func(int64) bool { return false })) == "" {
			return "", nil
		}
		dirt, err := a.Dirty(ctx, s, d.Step.Trust)
		if err != nil {
			return "", fmt.Errorf("#%d's item: %w", s.Number, err)
		}
		return of(state.Derive(s, a.AppSlug, dirt.Has)), nil
	}
	own, err := item(story)
	if err != nil || own == "" {
		return 0, err
	}
	open := map[string]bool{}
	for _, s := range d.snaps {
		if s.Closed || s.Parent != parent.Number || s.ParentRepo != "" {
			continue
		}
		id, err := item(s)
		if err != nil {
			return 0, err
		}
		if id != "" {
			open[id] = true
		}
	}
	visited := map[string]bool{own: true}
	count := 0
	for more := true; more; {
		more = false
		for _, it := range plan.Items {
			if visited[it.ID] || !open[it.ID] || !slices.ContainsFunc(it.DependsOn, func(dep string) bool { return visited[dep] }) {
				continue
			}
			visited[it.ID] = true
			count++
			more = true
		}
	}
	return count, nil
}
