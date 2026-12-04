package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/verify"
)

// This file files a failure of main (SPEC §7.5): step 4's check on main's
// tip that fails files one bug with no parent, at priority p0, before it
// posts the tip's check (Runs.mainTipCheck), as a story branch's failing
// tip files its own (failure.go), and a later failing tip comments on that
// bug while it's open instead. The bug carries the App's origin main=<SHA>
// alone (state.MainFailureOf), found again before any filing, so a replay
// files none twice. While main's tip is judged failure, the pick takes
// that bug first, and the tasks with no parent holding the worker step
// aside for it (mainAside, Runs.pickTask).

// mainBugPriority is the priority of the bug filed for a failure of main:
// every story branch and task builds on main.
const mainBugPriority = 0

// mainFailureWhat names the bug filed for main's failing tip tip, in the
// log and in its first move's comment.
func mainFailureWhat(tip string) string {
	return "the bug for main's failing tip " + tip
}

// mainFailure files the failure of tip, main's tip, which fails
// verify.commands with results (SPEC §7.5), before mainTipCheck posts its
// check: one bug for it (mainFile), unless the bug filed for an earlier
// failing tip of main is open (mainOpenBug): then that bug gets one
// comment instead, naming the tip and its failed commands
// (renderMainComment, mainComment). A write GitHub refuses with a 422
// (errFailureRefused) is warned of once, and isn't an error, so the check
// is posted anyway and the tip isn't checked again. Any other failure is
// returned, and nothing is posted, so the next pass judges the tip again.
func (d *Daemon) mainFailure(ctx context.Context, tip string, results []verify.CommandResult) error {
	a := d.Step.Applier
	var err error
	if bug, ok := d.mainOpenBug(tip); ok {
		err = d.mainComment(ctx, bug, tip, renderMainComment(tip, results))
	} else {
		_, err = d.mainFile(ctx, tip, results)
	}
	if errors.Is(err, errFailureRefused) {
		d.storyWarnOnce(0, "main-failure:"+tip, "%s/%s: main's failing tip %s isn't filed, so only its check is posted: %v",
			a.Owner, a.Repo, tip, err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("the failing tip: %w", err)
	}
	return nil
}

// mainFailureNames reports whether body, an issue's body by author, holds
// the App's origin of a failure of main at tip: the first main failure's
// origin among its markers the App wrote (github.TrustedMarkers,
// state.MainFailureOf) names it, as failureNames reads a story branch
// failure's.
func mainFailureNames(author github.Author, body, appSlug, tip string) bool {
	for _, m := range github.TrustedMarkers(author, body, appSlug) {
		if t, ok := state.MainFailureOf(m); ok {
			return t == tip
		}
	}
	return false
}

// mainBugFind finds the bug filed for main's failing tip tip, open or
// closed, among the snapshots the daemon holds (Daemon.snaps), at no
// request: one whose body holds the App's origin naming the tip
// (mainFailureNames). A body someone edited still counts while it keeps
// the App's marker, as for failureFind. Should two name the tip, the lower
// number wins, and that's logged.
func (d *Daemon) mainBugFind(tip string) (childFound, bool) {
	a := d.Step.Applier
	var found []childFound
	for _, n := range slices.Sorted(maps.Keys(d.snaps)) {
		if s := d.snaps[n]; s != nil && mainFailureNames(s.Author, s.Body, a.AppSlug, tip) {
			found = append(found, childFound{Number: n, Closed: s.Closed})
		}
	}
	if len(found) == 0 {
		return childFound{}, false
	}
	for _, other := range found[1:] {
		logr.Warnf("%s/%s: #%d and #%d were both filed for main's failing tip %s, so #%d is the one kept",
			a.Owner, a.Repo, found[0].Number, other.Number, tip, found[0].Number)
	}
	return found[0], true
}

// mainOpenBug is the open bug filed for a failure of main, from the
// snapshots the daemon holds, at no request, or false for none: an open
// bug with no parent, whose App origin names main's failing tip, a tip
// other than tip, as one filed for tip itself is its own filing, which
// mainFile finishes. One touched this pass, as by a close in step 2, isn't
// one, as its snapshot is out of date, as for failureOpenBug. Of several,
// the lowest number is.
func (d *Daemon) mainOpenBug(tip string) (*github.Snapshot, bool) {
	slug := d.Step.AppSlug
	for _, n := range slices.Sorted(maps.Keys(d.snaps)) {
		s := d.snaps[n]
		if s == nil || s.Closed || d.stale[n] || s.Parent != 0 || s.Type != "bug" {
			continue
		}
		if o := failureHeldOrigin(s, slug); o.MainTip != "" && o.MainTip != tip {
			return s, true
		}
	}
	return nil, false
}

// mainFile files the bug for tip, main's tip, which fails verify.commands
// with results (SPEC §7.5), and returns its number. Each write is checked
// first, so a replay, a restart or a crash between any two repeats none
// and loses none (SPEC §5.2):
//
//   - the bug: one found for the tip already (mainBugFind) is reused, open
//     or closed. Otherwise the App files it at once, with no parent, with
//     its title, its body, then its origin marker, origin main=<SHA>, its
//     type, as type:bug or the issue type on a repo that uses them,
//     priority:p0, and stage:ready (mainChild). A closed one found gets
//     nothing more;
//   - its first move, intake → ready on TriggerCreated, keyed event=t<SHA>
//     by the failing tip (failureKey), as a failure's bug's is written
//     (firstMove), with no parent.
//
// The bug is read again next pass (Daemon.reread). A 422 on the create is
// errFailureRefused, wrapped, as is a body over childMaxBody.
func (d *Daemon) mainFile(ctx context.Context, tip string, results []verify.CommandResult) (int, error) {
	a := d.Step.Applier
	what := mainFailureWhat(tip)
	wrap := func(err error) error { return fmt.Errorf("file %s: %w", what, err) }
	found, ok := d.mainBugFind(tip)
	var child *github.Snapshot // the bug filed in this pass, as the create answered
	if !ok {
		c, err := mainChild(tip, results, a.IssueTypes)
		if err != nil {
			return 0, wrap(err)
		}
		is, err := a.Client.CreateChild(ctx, a.Owner, a.Repo, c)
		if err != nil {
			if childRefused(err) {
				return 0, wrap(fmt.Errorf("%w: %w", errFailureRefused, err))
			}
			return 0, wrap(err)
		}
		found = childFound{Number: is.GetNumber(), ID: is.GetID()}
		child = childCreated(is, 0)
		logr.Infof("%s/%s: filed #%d, %s", a.Owner, a.Repo, found.Number, what)
	}
	if found.Closed {
		logr.Infof("%s/%s#%d: %s is closed, so it's left as it is", a.Owner, a.Repo, found.Number, what)
		return found.Number, nil
	}
	d.reread(found.Number, false)
	created := fmt.Sprintf("Filed for `main`, which fails its checks at `%s`.", tip)
	if err := d.Step.firstMove(ctx, 0, found.Number, what, state.Ready, failureKey(tip), created, child); err != nil {
		return 0, wrap(err)
	}
	return found.Number, nil
}

// mainChild is what CreateChild files for main's failing tip tip, which
// fails verify.commands with results (mainFile): its title and body, the
// body ending in its origin marker, main=<SHA> alone, its labels and its
// issue type, on a repo that uses them, where the type label is left off,
// as failureChild builds a failure's bug.
func mainChild(tip string, results []verify.CommandResult, issueTypes bool) (github.NewChild, error) {
	origin, err := github.FormatMarker(github.Marker{Kind: "origin", Fields: map[string]string{"main": tip}})
	if err != nil {
		return github.NewChild{}, fmt.Errorf("its origin marker: %w", err)
	}
	body := renderMainBug(fmt.Sprintf("p%d", mainBugPriority), tip, results) + "\n\n" + origin
	if n := textLen(body); n > childMaxBody {
		return github.NewChild{}, fmt.Errorf("%w: its body is %d characters, over %d", errFailureRefused, n, childMaxBody)
	}
	c := github.NewChild{Title: mainBugTitle(tip), Body: body}
	if issueTypes {
		c.Type = "Bug"
	} else {
		c.Labels = append(c.Labels, "type:bug")
	}
	stage, _ := state.Ready.Label()
	c.Labels = append(c.Labels, fmt.Sprintf("priority:p%d", mainBugPriority), stage)
	return c, nil
}

// mainComment comments text, escaped already, on bug, the open bug filed
// for a failure of main, for tip, a later failing tip of main, then the
// marker failure tip=<SHA>, checked first, as failureComment comments on a
// story branch failure's bug.
func (d *Daemon) mainComment(ctx context.Context, bug *github.Snapshot, tip, text string) error {
	return d.failureComment(ctx, bug, tip, text)
}

// mainBugHeld reports whether s, a snapshot the daemon holds, is a bug
// filed for a failure of main (SPEC §7.5): an open bug with no parent,
// whose App origin names main's failing tip, read as mainOpenBug reads it
// (failureHeldOrigin), at no request.
func (d *Daemon) mainBugHeld(s *github.Snapshot) bool {
	if s == nil || s.Closed || s.Parent != 0 || !strings.EqualFold(s.Type, "bug") {
		return false
	}
	return failureHeldOrigin(s, d.Step.AppSlug).MainTip != ""
}

// mainAside reports whether holder, an open issue the daemon holds at
// in-progress or verifying, by its stage label, which holds the one worker
// (SPEC §8.1's One task at a time), steps aside for taker, which would
// take it, while main's tip is judged failure (mainFails): taker is a bug
// filed for a failure of main (mainBugHeld), and holder a task with no
// parent that isn't one. Its work builds on main, which fails, so the bug,
// main's fix, takes the worker instead. A task in a story doesn't step
// aside, as its work follows its story's branch (failureAside). Once
// main's tip is judged success, no holder steps aside for the bug. A lease
// is never stepped aside for: pickHeld and workerFree judge it apart. It
// reads only memory, at no request.
func (d *Daemon) mainAside(holder, taker *github.Snapshot) bool {
	return holder != nil && taker != nil && holder.Number != taker.Number && holder.Parent == 0 &&
		d.mainFails() && d.mainBugHeld(taker) && !d.mainBugHeld(holder)
}

// mainWait is why s, a task the daemon holds, waits on main, or "" when it
// doesn't: while main's tip is judged failure (mainFails), a task with no
// parent, whose work builds on main, starts no run and gets no checks, at
// verifying or on its PR's merge with main, uncounted (Runs.runStage,
// Runs.verifyTask, Daemon.mergeTarget), but for a bug filed for a failure
// of main (mainBugHeld), main's fix. A task in a story follows its story
// branch instead, and once main's tip is judged success, nothing waits
// here. It reads only memory, at no request.
func (d *Daemon) mainWait(s *github.Snapshot) string {
	if s == nil || s.Parent != 0 || !d.mainFails() || d.mainBugHeld(s) {
		return ""
	}
	return "main's tip " + d.mainTip.Tip + " fails its checks"
}
