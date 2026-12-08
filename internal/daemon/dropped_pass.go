package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file is step 2 for the issues a revision held for a PR in place of
// their close (droppedOne, SPEC §6.4): a task whose PR was open, or merged
// since the last pass, when its parent's newly approved revision dropped
// it, and each open issue above it in the dropped subtree, each held with
// reason=dropped. Such a hold ends only with the issue's close:
//   - a task with no story's PR that merges into main closes it by its
//     "Closes #N", which the close judge accepts (closingAccepted), held
//     or not, and so does a trusted user's close, the owner's included:
//     neither is this file's; one GitHub hasn't closed the task for once
//     the merge is droppedCloseWait old, as after someone edited that line
//     out, closes it here, as not planned, as the drop of a task with no PR
//     does. What GitHub did is read, not the PR's body, as no parse of a
//     body matches every closing reference GitHub honours, and none else;
//     a task with a parent in this repo has no "Closes #N" by design, so
//     it stays held while its story can't be told, as when its parent's
//     plan doesn't read back;
//   - a task in a story's PR that merges into its story branch, or into
//     main once retargeted there, as the poll lists it (Daemon.prs),
//     closes nothing on GitHub, as it has no "Closes #N", so it's read
//     once, for its merger, and closes the task here: as completed for the
//     App's or a trusted user's merge, after its check carried over and
//     its branch deleted as any task in a story's (prMergedWrites), and as
//     not planned for anyone else's (droppedPass);
//   - a task's PR closed without merging, as the poll lists it, closes it
//     as not planned, here;
//   - an issue above it closes the same way once nothing below it is
//     open, as the snapshots held show, on the pass that closes the last
//     issue below it or a later one.
//
// It's judged from what the poll listed and the snapshots held, at no
// request, so a pass whose poll lists no change to a held issue's PR, or
// to an issue below it, makes none here (SPEC §8.1), but for the read of a
// PR listed merged. Only the close makes other requests: the issue's read
// for its ID, the reads and removals of its dependency links
// (droppedUnlink), or for a merge that completes the task, the merge's
// writes, then the move.

// droppedSet records the dirty content of s, an issue step 1 just
// succeeded on with dirt, while it's held for a PR (droppedHeld), for
// droppedPass's move, and forgets it otherwise.
func (d *Daemon) droppedSet(s *github.Snapshot, dirt Dirt) {
	if _, ok := droppedHeld(state.Derive(s, d.Step.AppSlug, dirt.Has)); !ok || s.Closed {
		delete(d.droppedDirt, s.Number)
		return
	}
	if d.droppedDirt == nil {
		d.droppedDirt = map[int]Dirt{}
	}
	d.droppedDirt[s.Number] = dirt
}

// droppedPROpen is Step.PROpenOf: the PR of task is (taskPR), and whether
// the poll lists it open, or merged, as one the App opened (Daemon.prs).
// A PR merged since the last pass, as by the App's merge on it, holds the
// task as an open one does, so droppedPass closes it for its merge, not as
// not planned.
func (d *Daemon) droppedPROpen(is state.Issue) (int, bool, bool) {
	pr := taskPR(is)
	p, ok := d.prs[pr]
	return pr, ok && p.Open, ok && p.Merged
}

// droppedPass closes each issue held for a PR (droppedSet) whose hold has
// ended, step 2 (SPEC §6.4, §8.1), after prPass and before the digest and
// assignment, deepest first, so an issue above one it closes closes on the
// same pass. A held issue whose step 1 failed this pass, or that a
// command touched, waits for its next pass, as in prPass. One ends when:
//   - its PR (taskPR), as the poll lists it, is closed without merging, or
//     merged into the task's story branch, or into main once retargeted
//     there, as one read of it says (droppedMerge), or it names none the
//     App opened, as an issue above a task has none. A PR listed open
//     leaves it held, and so does the merged PR of a task with no story
//     till GitHub has had droppedCloseWait to close the task, as by its
//     "Closes #N", or once it has, and of a task with a parent in this
//     repo whose story can't be told; and
//   - no open issue is below it, as the snapshots held show (droppedBelow).
//
// Its close removes every dependency link to and from it first
// (droppedUnlink), the issue's ID read for that, then moves it to closed as
// not planned, keyed apart from the hold (droppedClosedKey), with a comment
// saying why. So a crash between the two leaves it held, without links,
// and the next pass closes it, removing none twice. A merge by the App or
// a trusted user closes it as completed instead, keyed the same, with its
// links kept, after the merge's writes, each checked first (droppedEnd).
// A close the table
// refuses is a state error, reported once on the issue, and logged. The
// issues it closes get their items found again, so the digest and
// assignment show the close this pass, and each is read again next pass.
// It returns them, for assignment (assignPass). A failed read or write is
// the pass's error, and only that issue's, and its ancestors wait too: the
// next pass judges them again.
func (d *Daemon) droppedPass(ctx context.Context) (map[int]bool, error) {
	a := d.Step.Applier
	closed := map[int]bool{}
	var errs []error
	for _, n := range d.droppedOrder() {
		s, dirt := d.snaps[n], d.droppedDirt[n]
		if _, visited := d.inputs[n]; s == nil || s.Closed || d.stale[n] || !visited {
			continue
		}
		is := state.Derive(s, a.AppSlug, dirt.Has)
		hold, ok := droppedHeld(is)
		if !ok {
			continue
		}
		pr := taskPR(is)
		p, listed := d.prs[pr]
		if listed && p.Open {
			continue
		}
		var merge *prMerge
		if listed && p.Merged {
			mg, ok, err := d.droppedMerge(ctx, s, p)
			if err != nil {
				errs = append(errs, fmt.Errorf("close %s/%s#%d, held for a PR: %w", a.Owner, a.Repo, n, err))
				continue
			}
			if !ok {
				continue
			}
			merge = mg
		}
		if below := d.droppedBelow(n); below != 0 {
			logr.Debugf("%s/%s#%d: held for a PR, and #%d below it is open, so it stays held", a.Owner, a.Repo, n, below)
			continue
		}
		if err := d.droppedEnd(ctx, s, dirt, is, hold, pr, merge); err != nil {
			d.reread(n, false)
			errs = append(errs, fmt.Errorf("close %s/%s#%d, held for a PR: %w", a.Owner, a.Repo, n, err))
			continue
		}
		d.digestCacheSet(s, d.inputs[n], dirt, nil, false, false)
		d.reread(n, false)
		closed[n] = true
	}
	return closed, errors.Join(errs...)
}

// droppedMerge reads p, the PR of task s, held for it, which the poll
// lists merged, and returns it with its merger judged, and true, once it
// merged into s's story branch, or into main once retargeted there
// (prMergeRead), which ends the hold. A task with a parent in this repo
// whose merge that doesn't judge, as its parent's plan doesn't read back,
// its parent's snapshot is missing or its parent reads as no story, stays
// held, false, with no further read: its PR went into its story branch
// with no "Closes #N" (SPEC §11.5), so a merge into main with none tells
// nothing, and a later pass judges it again. A task with no parent in this
// repo is left held, false, at no request, till its PR's merge, as the
// poll lists its close, is droppedCloseWait old, as GitHub's close by a
// closing reference it honours, such as "Closes #N", lands by then. Then
// the PR is read once more, and the task too, and it's returned Unclosed,
// and true, once the PR reads as merged into main and the task as still
// open, as nothing on GitHub closed it, as after someone edited that line
// out, so the hold ends. A task that reads as closed stays held, as GitHub
// closed it, which the close judge judges once the poll lists it. Each
// read is one conditional request, made only while the task is held for
// the PR, as the close ends that.
func (d *Daemon) droppedMerge(ctx context.Context, s *github.Snapshot, p listedPR) (*prMerge, bool, error) {
	a, n := d.Step.Applier, s.Number
	mg, ok, err := d.prMergeRead(ctx, s, p)
	if err != nil {
		return nil, false, fmt.Errorf("its PR's merge: %w", err)
	}
	if ok {
		return &mg, true, nil
	}
	if s.Parent != 0 && s.ParentRepo == "" {
		logr.Debugf("%s/%s#%d: held for PR #%d, whose merge isn't judged while its parent #%d isn't read as its story, so it stays held", a.Owner, a.Repo, n, p.Number, s.Parent)
		return nil, false, nil
	}
	if age := a.Client.Now().Sub(p.ClosedAt); age < droppedCloseWait {
		logr.Debugf("%s/%s#%d: held for PR #%d, which merged %s ago, so it stays held for any close GitHub makes for the merge", a.Owner, a.Repo, n, p.Number, age)
		return nil, false, nil
	}
	pr, err := a.Client.PullRequest(ctx, a.Owner, a.Repo, p.Number)
	if err != nil {
		return nil, false, fmt.Errorf("read the merged PR #%d: %w", p.Number, err)
	}
	if !pr.Merged || pr.Base != prBase {
		logr.Debugf("%s/%s#%d: held for PR #%d, which reads as merged %t into %q, so it stays held", a.Owner, a.Repo, n, p.Number, pr.Merged, pr.Base)
		return nil, false, nil
	}
	is, _, err := a.Client.Issues.Get(ctx, a.Owner, a.Repo, n)
	if err != nil {
		return nil, false, fmt.Errorf("read it again: %w", err)
	}
	if is.GetState() == "closed" {
		logr.Debugf("%s/%s#%d: held for PR #%d, and reads as closed, as by its merge, so its close is judged once the poll lists it", a.Owner, a.Repo, n, p.Number)
		return nil, false, nil
	}
	logr.Infof("%s/%s#%d: its PR #%d merged into %s, and nothing on GitHub closed it", a.Owner, a.Repo, n, p.Number, prBase)
	return &prMerge{PR: pr, Main: true, Unclosed: true}, true, nil
}

// droppedCloseWait is how long after the merge into main of a held task's
// PR, with no story, droppedMerge waits for GitHub to close the task, by a
// closing reference GitHub honours in the PR or its squash commit, before
// it reads whether GitHub did. GitHub's close lands seconds after the
// merge, so this is that with a wide margin.
const droppedCloseWait = 10 * time.Minute

// droppedEnd closes s, held for a PR by hold with dirt, whose state is is,
// once its task PR, pr, closed without merging, or merged into its story
// branch, or into main once retargeted there, merge, or with pr naming
// none, nothing below it is open: its links go first (droppedUnlink), then
// it moves to closed, as not planned, keyed apart from hold
// (droppedClosedKey). A merge by the App or a trusted user closes it as
// completed instead, as any task in a story (SPEC §6.4, §7.5): the check
// carried over, for the App's into the story branch, and the task's
// branch deleted first (prMergedWrites), and its links kept, as a close
// that completes the task leaves its dependents' links, which it no longer
// blocks. Anyone else's merge closes it as not planned, as its plan
// dropped it, and so does a merge into main that didn't close the task,
// Unclosed, as nothing on GitHub closed it. Each comment names the
// retarget, for a merge into main in a story. A state error is logged,
// and left as Transition reported it.
func (d *Daemon) droppedEnd(ctx context.Context, s *github.Snapshot, dirt Dirt, is state.Issue, hold github.Marker, pr int, merge *prMerge) error {
	a, n := d.Step.Applier, s.Number
	key, ok := droppedHoldKey(hold)
	if !ok {
		return fmt.Errorf("its hold's marker %v has no key", hold.Fields)
	}
	reason, text := "not_planned", "Closed as not planned: nothing below this issue is open now, and a plan's revision dropped it."
	if _, ok := d.prs[pr]; ok {
		text = fmt.Sprintf("Closed as not planned: its PR #%d was closed without merging, and a plan's revision dropped it.", pr)
	}
	switch {
	case merge != nil && merge.Unclosed:
		text = fmt.Sprintf("Closed as not planned: its PR #%d merged into `%s`, but GitHub didn't close this issue for the merge, and a plan's revision dropped it.", pr, prBase)
	case merge != nil && (merge.App || merge.Trusted):
		if err := d.prMergedWrites(ctx, s, is, *merge); err != nil {
			return fmt.Errorf("its PR's merge: %w", err)
		}
		by := merge.PR.MergedBy
		if merge.App {
			by = ""
		}
		reason, text = "completed", renderMergedClose(pr, merge.PR.MergeCommitSHA, by, merge.Main)+" A plan's revision dropped it, but its PR merged first."
	case merge != nil:
		who := "`" + defuse(merge.PR.MergedBy) + "`, who isn't trusted"
		if merge.PR.MergedBy == "" {
			who = "someone GitHub doesn't name"
		}
		text = fmt.Sprintf("Closed as not planned: its PR #%d was %s, and a plan's revision dropped it.", pr, mergedBy(merge.Main, who))
	}
	if reason == "not_planned" {
		listed, _, err := a.Client.Issues.Get(ctx, a.Owner, a.Repo, n)
		if err != nil {
			return fmt.Errorf("read its ID: %w", err)
		}
		if err := d.Step.droppedUnlink(ctx, n, listed.GetID()); err != nil {
			return fmt.Errorf("unlink: %w", err)
		}
	}
	m := Move{To: state.Closed, StateReason: reason, Trigger: state.TriggerClosed, Key: droppedClosedKey(key), Text: text}
	err := a.Transition(ctx, s, dirt.Has, m)
	if StateError(err) {
		logr.Warnf("%s/%s#%d: left open and held, though its hold for a PR has ended: %v", a.Owner, a.Repo, n, err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("close: %w", err)
	}
	logr.Infof("%s/%s#%d: closed as %s, as its hold for a PR has ended", a.Owner, a.Repo, n, reason)
	return nil
}

// droppedHoldKey is the key hold, a hold's transition marker for a PR
// (droppedOne), carries, as droppedKey chose it: its event=, or else any
// key field, and whether it has one.
func droppedHoldKey(hold github.Marker) (state.Key, bool) {
	for _, f := range keyFields {
		if id := hold.Fields[f]; id != "" {
			return state.Key{Field: f, ID: id}, true
		}
	}
	return state.Key{}, false
}

// droppedBelow is an open issue below n, as the snapshots held show, or 0
// for none: one whose snapshot names n as its parent, or one closed with
// its close still to judge, or reopened by that judging, whose last
// snapshot named n (Daemon.closingBelow), as it may be open again.
func (d *Daemon) droppedBelow(n int) int {
	for _, m := range slices.Sorted(maps.Keys(d.snaps)) {
		if s := d.snaps[m]; s != nil && !s.Closed && s.Parent == n && s.ParentRepo == "" {
			return m
		}
	}
	for _, m := range slices.Sorted(maps.Keys(d.closingBelow)) {
		if d.closingBelow[m] == n {
			return m
		}
	}
	return 0
}

// droppedOrder is each issue held for a PR (Daemon.droppedDirt), deepest
// first, as the parents in the snapshots held show, then by number, so an
// issue above one droppedPass closes comes after it.
func (d *Daemon) droppedOrder() []int {
	depth := func(n int) int {
		k, seen := 0, map[int]bool{}
		for s := d.snaps[n]; s != nil && s.Parent != 0 && s.ParentRepo == "" && !seen[s.Parent]; s = d.snaps[s.Parent] {
			seen[s.Parent] = true
			k++
		}
		return k
	}
	order := slices.Sorted(maps.Keys(d.droppedDirt))
	slices.SortStableFunc(order, func(x, y int) int { return depth(y) - depth(x) })
	return order
}
