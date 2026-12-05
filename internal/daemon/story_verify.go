package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/verify"
)

// This file is step 3's story verification, as far as its commands (SPEC
// §7.3, §8.1, §10.3): a story, or an epic planned into tasks, whose
// children are all closed, their closes judged and accepted, is due, on
// its branch's tip once that tip's checks pass (§7.5), or on main's commit
// for a story with no branch. verify.story_commands run on that commit
// once per tip and sub-issue list, one story a pass, and their results are
// kept for the story verifier's run, which the Stage registered at planned
// starts. A clean story-verify marker naming the tip and the list stops
// both.

// storyVerifyKind is the kind of the marker on the App's comment on a
// story verifier run's verdict (SPEC §5): story-verify verdict=<pass|
// findings> run=<run id> tip=<SHA> children=<n>,<n>, and a pass's
// title_type=<type>.
const storyVerifyKind = "story-verify"

// storyVerified reports whether is, a story's state, has a clean
// story-verify marker naming tip, the commit verified, and children, its
// sub-issue list as storyChildrenList gives it. is.Markers are the clean
// ones the App wrote (state.Derive).
func storyVerified(is state.Issue, tip, children string) bool {
	return slices.ContainsFunc(is.Markers, func(m github.Marker) bool {
		return m.Kind == storyVerifyKind && tip != "" && m.Fields["tip"] == tip && m.Fields["children"] == children
	})
}

// storyVerdictLatest is the verdict, pass or findings, and the tip of is's
// latest clean story-verify marker, a story's state (as for
// storyVerified), or "" and "" with none.
func storyVerdictLatest(is state.Issue) (verdict, tip string) {
	for _, m := range slices.Backward(is.Markers) {
		if m.Kind == storyVerifyKind {
			return m.Fields["verdict"], m.Fields["tip"]
		}
	}
	return "", ""
}

// storyTitleTypeLatest is the type of the story PR's title that is's
// latest clean story-verify marker names, decoded, when it's a pass (as
// for storyVerdictLatest), or "" with none, after findings, or for a value
// that doesn't decode.
func storyTitleTypeLatest(is state.Issue) string {
	for _, m := range slices.Backward(is.Markers) {
		if m.Kind != storyVerifyKind {
			continue
		}
		if m.Fields["verdict"] != verdictPass {
			return ""
		}
		t, err := github.DecodeValue(m.Fields["title_type"])
		if err != nil {
			return ""
		}
		return t
	}
	return ""
}

// storyChildrenList is story's sub-issues in this repo, open and closed, as
// plannerSubIssues lists them, by number, sorted and joined by commas, or
// state.CreatedNone with none. It costs one request a page of 100.
func (d *Daemon) storyChildrenList(ctx context.Context, story *github.Snapshot) (string, error) {
	subs, err := plannerSubIssues(ctx, d.Step.Applier, story.Number)
	if err != nil {
		return "", err
	}
	var ns []int
	for _, sub := range subs {
		if sub.Repo == "" {
			ns = append(ns, sub.Number)
		}
	}
	return joinNumbers(ns), nil
}

// joinNumbers is ns, sorted and joined by commas, or state.CreatedNone
// with none.
func joinNumbers(ns []int) string {
	if len(ns) == 0 {
		return state.CreatedNone
	}
	parts := make([]string, 0, len(ns))
	for _, n := range slices.Sorted(slices.Values(ns)) {
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, ",")
}

// storyKey is what a due story is judged by at no request: the commit
// its commands run on, its record's children, and the issues the poll
// last listed closed below it (storyClosedKey). While it's unchanged, the
// story's sub-issue list read last stands (Daemon.storyStands, storyPass).
type storyKey struct {
	Tip, Record, Closed string
}

// storyStand is a story's tip and sub-issue list a clean story-verify
// marker names, with the key it was judged due with (Daemon.storyStands).
type storyStand struct {
	Key      storyKey
	Children string
}

// storyPass is the results of verify.story_commands on a due story's
// commit, Tip, with Children its sub-issue list then, and the key it was
// judged due with, so a pass where that's unchanged reads no list
// (Runs.storyPassed), and Branch its branch, or "" for main.
type storyPass struct {
	Tip, Children string
	Branch        string
	Results       []verify.CommandResult
	key           storyKey
}

// holds reports whether p is of tip with the sub-issue list children.
func (p storyPass) holds(tip, children string) bool {
	return p.Tip == tip && p.Children == children
}

// storyVerifyTarget is what a due story is verified on: its branch, or ""
// with none, the commit, its tip or main's, and the baseline, the merge
// base of tip and main, or main itself, with the story's state and the
// key it was judged due with (storyVerifyDue).
type storyVerifyTarget struct {
	Branch, Tip, Baseline string
	Issue                 state.Issue
	Key                   storyKey
}

// storyClosedKey is a hash of the issues the poll last listed closed below
// story (Daemon.closedBelow), for its storyKey: an issue below the story,
// one added by hand included, is among them once it closes, and the daemon
// holds no snapshot of it then, so a change below the story changes it, at
// no request, while a close anywhere else doesn't.
func (d *Daemon) storyClosedKey(story int) string {
	h := fnv.New64a()
	for _, n := range slices.Sorted(maps.Keys(d.closedBelow)) {
		if d.closedBelow[n] != story {
			continue
		}
		h.Write(strconv.AppendInt(nil, int64(n), 10))
		h.Write([]byte{','})
	}
	return strconv.FormatUint(h.Sum64(), 16)
}

// closedBelowSet keeps, for issue n, just listed closed, the parent it's
// below (Daemon.closedBelow): listed, the one the poll listed, or else the
// one named by s, the snapshot held of it, which leave then drops. One
// below no parent is forgotten.
func (d *Daemon) closedBelowSet(n int, s *github.Snapshot, listed int) {
	p := listed
	if p == 0 && s != nil {
		p = s.Parent
	}
	if p == 0 {
		delete(d.closedBelow, n)
		return
	}
	if d.closedBelow == nil {
		d.closedBelow = map[int]int{}
	}
	d.closedBelow[n] = p
}

// storyVerifyDue reports whether s is due for story verification (SPEC
// §7.3), and what on: s is open, not held, a story or an epic planned into
// tasks (storyIssue), at planned by its markers, with the record of its
// approved plan revision's children (epicCloseChildren), each one listed
// closed with its close judged and accepted, and no open issue below it
// (digestDoneStands). Its branch is the one with its prefix in the bare
// clone (storyBranch): its tip counts once its issuedog/tip is success
// (tipSuccess). A story with no branch is due on main's commit as the
// pass's sync left it, with no check waited for. Two branches by its
// prefix, a tip with no success, a plan that isn't of tasks, or one whose
// data doesn't read back, are warned of once (storyWarnOnce), and it isn't
// due. The story's storyStands is forgotten once its key changes. It reads
// memory, the snapshot and the bare repo, at no request.
func (d *Daemon) storyVerifyDue(ctx context.Context, s *github.Snapshot) (storyVerifyTarget, bool, error) {
	a, n := d.Step.Applier, s.Number
	if s.Closed || stageOf(s) == state.Held {
		return storyVerifyTarget{}, false, nil
	}
	if class, err := state.ClassOf(state.Item{Type: s.Type, HasParent: s.Parent != 0}); err != nil || class&(state.AnyStory|state.ClassEpic) == 0 {
		return storyVerifyTarget{}, false, nil
	}
	dirt, err := a.Dirty(ctx, s, d.Step.Trust)
	if err != nil {
		return storyVerifyTarget{}, false, err
	}
	is := state.Derive(s, a.AppSlug, dirt.Has)
	if is.Stage != state.Planned {
		return storyVerifyTarget{}, false, nil
	}
	story, err := storyIssue(s, a.AppSlug, dirt.Has)
	if err != nil {
		d.storyWarnOnce(n, "plan:"+err.Error(), "%s/%s#%d isn't verified as a story, as it can't tell what its plan is of: %v", a.Owner, a.Repo, n, err)
		return storyVerifyTarget{}, false, nil
	}
	if !story {
		d.storyWarnOnce(n, "verify:no-story", "%s/%s#%d isn't verified as a story, as it isn't a story or an epic planned into tasks", a.Owner, a.Repo, n)
		return storyVerifyTarget{}, false, nil
	}
	children, _, err := epicCloseChildren(s, a.AppSlug, dirt.Has, is)
	if err != nil {
		d.storyWarnOnce(n, "plan:"+err.Error(), "%s/%s#%d isn't verified as a story, as it can't tell what its plan is of: %v", a.Owner, a.Repo, n, err)
		return storyVerifyTarget{}, false, nil
	}
	if children == nil || !d.digestDoneStands(waitItem{Issue: n, Kind: waitDone, Children: children}) {
		return storyVerifyTarget{}, false, nil
	}
	branch, tip, err := d.storyBranch(ctx, s)
	switch {
	case errors.Is(err, errTwoBranches):
		d.storyWarnOnce(n, "branches:"+err.Error(), "%s/%s#%d isn't verified as a story, as it can't tell which is its branch: %v", a.Owner, a.Repo, n, err)
		return storyVerifyTarget{}, false, nil
	case err != nil:
		return storyVerifyTarget{}, false, err
	}
	main, err := d.Clone.Resolve(ctx, "main")
	if err != nil {
		return storyVerifyTarget{}, false, fmt.Errorf("read main: %w", err)
	}
	t := storyVerifyTarget{Branch: branch, Tip: tip, Issue: is}
	if tip == "" {
		t.Branch, t.Tip, t.Baseline = "", main, main
	} else {
		if !d.tipSuccess(branch, tip) {
			d.storyWarnOnce(n, "verify-tip:"+tip, "%s/%s#%d isn't verified as a story yet, as its branch %s's tip %s %s",
				a.Owner, a.Repo, n, branch, tip, d.tipWhy(branch, tip))
			return storyVerifyTarget{}, false, nil
		}
		t.Baseline, err = verify.BaseOf(ctx, verify.Facts{Repo: d.Clone, Head: tip, Target: main, Config: d.Config.Verify})
		if err != nil {
			return storyVerifyTarget{}, false, fmt.Errorf("read the story's baseline at %s: %w", tip, err)
		}
	}
	t.Key = storyKey{Tip: t.Tip, Record: joinNumbers(children), Closed: d.storyClosedKey(n)}
	if st, ok := d.storyStands[n]; ok && st.Key != t.Key {
		delete(d.storyStands, n)
	}
	return t, true, nil
}

// storyVerify is step 3's story verification (SPEC §7.3, §8.1, §10.3),
// which Work runs after the other stages' work and before triage. It looks
// at each of ready, by priority then number, but issue skip, that is due
// (storyVerifyDue), and reports whether it ran one's commands: one story a
// pass. A story whose clean story-verify marker names its commit and its
// sub-issue list (storyVerified) is verified, and is kept as such
// (Daemon.storyStands), as is one whose commands' results are kept for
// them (storyPassed): while its key is unchanged, it makes no request.
// Otherwise its sub-issue list is read, one request. A story whose results
// are kept for its commit and that list goes to the Stage registered at
// planned, if any, through RunStage. Otherwise verify.story_commands run on
// its commit, as agent, in a fresh checkout named by a new ID, every one
// even after one fails (verify.Commands.Run), and their results are kept
// for the commit and the list. With no story commands, nothing runs, and
// the story is kept with no results. With no Commands, no story is
// verified, as no task is checked.
func (r *Runs) storyVerify(ctx context.Context, ready []Ready, skip int) (bool, error) {
	if r.Commands == nil {
		return false, nil
	}
	d := r.Daemon
	a := d.Step.Applier
	ready = slices.Clone(ready)
	slices.SortStableFunc(ready, func(x, y Ready) int {
		return cmp.Or(cmp.Compare(priority(x.S), priority(y.S)), cmp.Compare(x.S.Number, y.S.Number))
	})
	for _, rd := range ready {
		s, n := rd.S, rd.S.Number
		if n == skip || s.Closed {
			continue
		}
		t, due, err := d.storyVerifyDue(ctx, s)
		if err != nil {
			return false, fmt.Errorf("#%d: %w", n, err)
		}
		if !due {
			continue
		}
		if _, ok := d.storyStands[n]; ok {
			continue
		}
		p, kept := r.storyPassed[n]
		list := p.Children
		if !kept || p.key != t.Key {
			if list, err = d.storyChildrenList(ctx, s); err != nil {
				return false, fmt.Errorf("#%d: %w", n, err)
			}
		}
		if storyVerified(t.Issue, t.Tip, list) {
			if d.storyStands == nil {
				d.storyStands = map[int]storyStand{}
			}
			d.storyStands[n] = storyStand{Key: t.Key, Children: list}
			logr.Debugf("%s/%s#%d: a story-verify marker names %s with its children %s, so it's verified", a.Owner, a.Repo, n, t.Tip, list)
			continue
		}
		if kept && p.holds(t.Tip, list) {
			p.key = t.Key
			r.storyPassed[n] = p
			st, ok := r.Stages[state.Planned]
			if !ok {
				logr.Debugf("%s/%s#%d: its story commands passed on %s with its children %s, and no story verifier runs yet", a.Owner, a.Repo, n, t.Tip, list)
				continue
			}
			ran, err := r.RunStage(ctx, rd, st)
			switch {
			case err != nil:
				return ran, fmt.Errorf("the %s on #%d: %w", st.Agent(), n, err)
			case ran:
				return true, nil
			}
			continue
		}
		var results []verify.CommandResult
		if cmds := d.Config.Verify.StoryCommands; len(cmds) > 0 {
			if results, err = r.Commands.Run(ctx, r.newID(), t.Tip, cmds); err != nil {
				return true, fmt.Errorf("#%d: run its story commands on %s: %w", n, t.Tip, err)
			}
		}
		if r.storyPassed == nil {
			r.storyPassed = map[int]storyPass{}
		}
		r.storyPassed[n] = storyPass{Tip: t.Tip, Branch: t.Branch, Children: list, Results: results, key: t.Key}
		on := "its branch " + t.Branch + "'s tip " + t.Tip
		if t.Branch == "" {
			on = "main's " + t.Tip + ", as it has no branch"
		}
		logr.Infof("%s/%s#%d: its story commands ran on %s, against the baseline %s, with its children %s: %d of %d failed",
			a.Owner, a.Repo, n, on, t.Baseline, list, commandsFailed(results), len(results))
		return true, nil
	}
	return false, nil
}
