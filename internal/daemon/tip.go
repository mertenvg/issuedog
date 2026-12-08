package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/verify"
)

// This file is step 4's checks on a story branch's tip (SPEC §7.5, §8.1,
// §10.1, §10.4): each new tip of an open story's branch, whoever made it,
// gets SPEC §10.1's rules 1, 2, 3 and 7, on the diff from the story's
// baseline, the merge base of the tip and main, and its issuedog/tip check
// says the result, naming the branch in its external_id. Rules 4 to 6 are
// about one task's diff, so they don't run on a story's.

// tipCheckID is the external_id of each issuedog/tip check the App posts
// (SPEC §5, §10.4): branch=<name>, the story branch the commit is the tip
// of, as only a check naming the branch counts for it (SPEC §7.5).
func tipCheckID(branch string) string { return "branch=" + branch }

// tipChecked is the newest of runs, newest first, that's the App's, app's,
// named issuedog/tip, and names branch in its external_id (tipCheckID), and
// true, or false with none. Another App's check, one naming another
// branch, as on a commit that's the tip of two, and an issuedog/verify,
// such as a task's, don't count (SPEC §7.5).
func tipChecked(runs []github.CheckRun, app int64, branch string) (github.CheckRun, bool) {
	for _, c := range runs {
		if c.AppID == app && c.Name == github.TipCheck && c.ExternalID == tipCheckID(branch) {
			return c, true
		}
	}
	return github.CheckRun{}, false
}

// Titles of the issuedog/tip check the App posts on a story branch's tip
// (SPEC §10.4).
const (
	tipPassTitle = "issuedog checked this story branch's tip"
	tipFailTitle = "This story branch's tip fails its checks"
)

// tipCheck is step 4's checks on a story branch's tip (SPEC §7.5, §8.1),
// which Work runs after task work at in-progress and before the checks at
// verifying, only on a pass where no task work ran, so the commands never
// overlap a claude run. It looks at each of ready, by priority then
// number, but issue skip, whose snapshot is from before the result resume
// just applied to it, that is an open story or epic, by its type, not held,
// and reports whether it checked one's tip: one tip a pass.
//
// Its branch is the one with its prefix in the bare clone, as the pass's
// sync left it (storyBranch), and its tip that branch's, at no request.
// It's skipped, with no request, when it has no branch yet, or when its
// tip is the one judged last (Daemon.tips), so an unchanged tip costs
// nothing, or when it's backed off (tipBackedOff): its checks failed to
// run or post less than tipBackoff ago, by GitHub's clock, so they don't
// run again every pass, and the pass goes on to the next story. Two branches with its prefix get no check, and that's warned of
// once (storyWarnOnce). Then an epic, read with its dirty content, counts
// only when its approved plan is of tasks (storyIssue); one whose plan
// data doesn't read back is warned of once too, and gets no check.
//
// Otherwise, before the tip is judged, each open conflict bug of the story
// it makes moot is closed, its open PR first (conflictMoot), at no request
// for a story with none; a tip that holds the main commit of skip, a
// conflict bug of the story, waits for the next pass. Then the App's
// issuedog/tip checks on the tip are read, one request: the newest naming
// the branch (tipChecked), as after a restart, or for a tip the App's merge
// carried a check to, judges the tip, and nothing runs. A failure there
// that no open issue below the story holds (failureHeld), as when a
// conflict bug whose own head the tip is took it before its close, is
// filed from the check's summary first (tipRefile), once: a failure to
// file backs the tip off, as one of tipJudge's does. One the summary
// doesn't say fails rule 2 waits, unjudged, for the next pass while an
// open failure's bug of the story was written to this pass
// (failureOpenBugStale): that pass reads the bug again, and comments the
// failure on it if it's still open, so no second bug is filed. A tip
// pushed by a person is checked as any other is. Then the tip is checked (tipJudge),
// and its check posted. A failure there backs the tip off (tipFail), and
// is returned on this pass alone, which Work returns once the rest of
// step 4 has run.
func (r *Runs) tipCheck(ctx context.Context, ready []Ready, skip int) (bool, error) {
	if r.Commands == nil {
		return false, nil
	}
	a, d := r.Daemon.Step.Applier, r.Daemon
	for _, rd := range ready {
		s, n := rd.S, rd.S.Number
		if n == skip || s.Closed || stageOf(s) == state.Held {
			continue
		}
		if class, err := state.ClassOf(state.Item{Type: s.Type, HasParent: s.Parent != 0}); err != nil || class&(state.AnyStory|state.ClassEpic) == 0 {
			continue
		}
		branch, tip, err := d.storyBranch(ctx, s)
		switch {
		case errors.Is(err, errTwoBranches):
			d.storyWarnOnce(n, "branches:"+err.Error(), "%s/%s#%d: its branch's tip isn't checked, as it can't tell which is its branch: %v",
				a.Owner, a.Repo, n, err)
			continue
		case err != nil:
			return false, fmt.Errorf("the tip of #%d's branch: %w", n, err)
		case tip == "":
			continue
		}
		if j, ok := d.tips[branch]; ok && j.Tip == tip {
			continue
		}
		if at, ok := d.tipBackedOff(branch, tip, a.Client.Now()); ok {
			logr.Debugf("%s/%s#%d: its branch %s's tip %s isn't checked again till %s, as its checks failed to run or post at %s",
				a.Owner, a.Repo, n, branch, tip, at.Add(tipBackoff).Format(time.RFC3339), at.Format(time.RFC3339))
			continue
		}
		dirt, err := a.Dirty(ctx, s, d.Step.Trust)
		if err != nil {
			return false, fmt.Errorf("the tip of #%d's branch %s: %w", n, branch, err)
		}
		story, err := storyIssue(s, a.AppSlug, dirt.Has)
		if err != nil {
			d.storyWarnOnce(n, "plan:"+err.Error(), "%s/%s#%d: its branch %s's tip isn't checked, as it can't tell what its plan is of: %v",
				a.Owner, a.Repo, n, branch, err)
			continue
		}
		if !story {
			logr.Debugf("%s/%s#%d isn't a story or an epic planned into tasks, so its branch %s's tip isn't checked", a.Owner, a.Repo, n, branch)
			continue
		}
		judge, err := r.conflictMoot(ctx, s, tip, skip)
		if err != nil {
			return false, fmt.Errorf("the tip of #%d's branch %s: %w", n, branch, err)
		}
		if !judge {
			continue
		}
		runs, err := a.Client.CheckRuns(ctx, a.Owner, a.Repo, tip, github.TipCheck)
		if err != nil {
			return false, fmt.Errorf("the tip of #%d's branch %s: read its checks: %w", n, branch, err)
		}
		if c, ok := tipChecked(runs, a.Client.AppID(), branch); ok {
			if c.Conclusion == checkFailure && !d.failureHeld(n, tip) {
				if !tipCheckRule2(c.Summary) && d.failureOpenBugStale(n, tip) {
					logr.Debugf("%s/%s#%d: its branch %s's failing tip %s is filed from its check on a later pass, as an open failure's bug of the story was written to this pass, and is read again then",
						a.Owner, a.Repo, n, branch, tip)
					continue
				}
				if err := r.tipRefile(ctx, s, branch, tip, c.Summary); err != nil {
					d.tipFail(branch, tip, a.Client.Now())
					return true, fmt.Errorf("the tip of #%d's branch %s: file its failure from its check: %w", n, branch, err)
				}
			}
			d.tipJudge(branch, tip, c.Conclusion)
			logr.Debugf("%s/%s#%d: its branch %s's tip %s has the App's %s naming it as %s already, so nothing runs",
				a.Owner, a.Repo, n, branch, tip, github.TipCheck, c.Conclusion)
			continue
		}
		main, err := d.Clone.Resolve(ctx, "main")
		if err != nil {
			return false, fmt.Errorf("the tip of #%d's branch %s: read main: %w", n, branch, err)
		}
		if err := r.tipJudge(ctx, s, branch, tip, main); err != nil {
			d.tipFail(branch, tip, a.Client.Now())
			return true, fmt.Errorf("the tip of #%d's branch %s: %w", n, branch, err)
		}
		return true, nil
	}
	return false, nil
}

// tipBackoff is how long a story branch's tip whose checks failed to run
// or post waits before step 4 checks it again (tipBackedOff), unless the
// branch moves on to a new tip first.
const tipBackoff = 5 * time.Minute

// tipFailure is the tip of a story branch whose checks failed to run or
// post, and when, by GitHub's clock (Daemon.tipFailed).
type tipFailure struct {
	Tip string
	At  time.Time
}

// tipFail backs off tip, branch's tip, whose checks failed to run or post
// at now (tipBackedOff).
func (d *Daemon) tipFail(branch, tip string, now time.Time) {
	if d.tipFailed == nil {
		d.tipFailed = map[string]tipFailure{}
	}
	d.tipFailed[branch] = tipFailure{Tip: tip, At: now}
}

// tipBackedOff reports whether tip, branch's tip, is backed off at now,
// and when its checks failed: they failed to run or post on that tip less
// than tipBackoff before now (tipFail). A new tip, or the end of the wait,
// ends it and forgets the failure, as a judgment of the tip does
// (Daemon.tipJudge).
func (d *Daemon) tipBackedOff(branch, tip string, now time.Time) (time.Time, bool) {
	f, ok := d.tipFailed[branch]
	if !ok {
		return time.Time{}, false
	}
	if f.Tip != tip || !now.Before(f.At.Add(tipBackoff)) {
		delete(d.tipFailed, branch)
		return time.Time{}, false
	}
	return f.At, true
}

// tipJudge checks tip, story's branch's tip, by SPEC §10.1's rules 1, 2, 3
// and 7, in the bare repo, and posts its issuedog/tip check (tipPost). The
// story's baseline is the one merge base of tip and main's commit main
// (verify.BaseOf): rule 2's baseline, and the start of rule 3's diff. A
// tip with no merge base with main, or more than one, fails rule 2, as it
// has no baseline, as the checks at verifying judge such a head
// (verifyChecks). Rule 2 runs first, and its failure stops the checks, so
// no command runs on a tip that changes agent config. Otherwise the
// commands run in a fresh checkout of tip, named by a new ID, every one
// even after one fails, then rule 3 and rule 7, with main as its target. A
// failure to read the bare repo, or to run the commands, is an error, and
// posts nothing. A tip that fails files its failure first (tipFile), so
// the check, posted last, stands as the record that it's filed (SPEC
// §7.5): a failure to file is an error too, and posts nothing, so the next
// pass checks the tip again, and finds what was filed.
func (r *Runs) tipJudge(ctx context.Context, story *github.Snapshot, branch, tip, main string) error {
	a, n := r.Daemon.Step.Applier, story.Number
	cfg := r.Daemon.Config.Verify
	f := verify.Facts{Repo: r.Daemon.Clone, Head: tip, Target: main, Config: cfg}
	var (
		findings []verify.Finding
		results  []verify.CommandResult
	)
	base, err := verify.BaseOf(ctx, f)
	switch {
	case errors.Is(err, verify.ErrMergeBases):
		findings = []verify.Finding{{Rule: 2, Name: "protected paths", Detail: tipMergeBasesDetail(main, err)}}
	case err != nil:
		return fmt.Errorf("read the story's baseline: %w", err)
	default:
		f.Baseline, f.Base = base, base
		findings, results, err = r.tipRules(ctx, f)
		if err != nil {
			return fmt.Errorf("check the tip: %w", err)
		}
	}
	conclusion := checkSuccess
	if len(findings) > 0 || commandsFailed(results) > 0 {
		conclusion = checkFailure
		logr.Infof("%s/%s#%d: its branch %s's tip %s fails its checks against main's %s, in %d rules and %d commands",
			a.Owner, a.Repo, n, branch, tip, main, len(findings), commandsFailed(results))
		pri := "p" + strconv.Itoa(priority(story))
		filing := tipFiling{Bug: renderFailureBug(n, pri, branch, tip, base, findings, results),
			Comment: renderFailureComment(branch, tip, base, findings, results)}
		if k := slices.IndexFunc(findings, func(f verify.Finding) bool { return f.Rule == 2 }); k >= 0 {
			filing.Rule2 = findingSection(findings[k])
		}
		if err := r.tipFile(ctx, story, branch, tip, filing); err != nil {
			return fmt.Errorf("file its failure: %w", err)
		}
	} else {
		logr.Infof("%s/%s#%d: its branch %s's tip %s passes its checks against main's %s", a.Owner, a.Repo, n, branch, tip, main)
	}
	if err := r.Daemon.tipPost(ctx, n, branch, tip, conclusion, renderTipCheck(n, branch, tip, base, findings, results)); err != nil {
		return fmt.Errorf("post its check: %w", err)
	}
	return nil
}

// tipRules runs rule 2 on f, a story branch's tip with its baseline, then
// unless that fails, rule 1's commands, then rules 3 and 7, and returns
// each rule's finding, and the commands' results (tipJudge).
func (r *Runs) tipRules(ctx context.Context, f verify.Facts) ([]verify.Finding, []verify.CommandResult, error) {
	protected, err := verify.Rule2(ctx, f)
	if err != nil {
		return nil, nil, fmt.Errorf("check rule 2: %w", err)
	}
	if protected != nil {
		return []verify.Finding{*protected}, nil, nil
	}
	results, err := r.Commands.Run(ctx, r.newID(), f.Head, f.Config.Commands)
	if err != nil {
		return nil, nil, fmt.Errorf("rule 1: %w", err)
	}
	var findings []verify.Finding
	for _, rule := range []func(context.Context, verify.Facts) (*verify.Finding, error){verify.Rule3, verify.Rule7} {
		finding, err := rule(ctx, f)
		if err != nil {
			return nil, nil, fmt.Errorf("check the rules: %w", err)
		}
		if finding != nil {
			findings = append(findings, *finding)
		}
	}
	return findings, results, nil
}

// tipFiling is what tipFile files for a failing tip, each escaped: Rule2,
// rule 2's failure, for the human task's body (renderFailureHuman), or ""
// for a tip that passes rule 2; Bug, the bug's body; and Comment, the
// comment on an open failure's bug.
type tipFiling struct {
	Rule2, Bug, Comment string
}

// tipFile files the failure of tip, story's branch's tip, which fails its
// checks, with f, what it files (SPEC §7.5, A failure on the story
// branch), before tipJudge posts its check, or once tipRefile finds no
// open issue holds it:
//
//   - a tip that fails rule 2, as one with no baseline does, files one
//     human task, whatever else it fails;
//   - any other files one bug, naming each failed check and its output,
//     unless a failure's bug of the story is open (failureOpenBug), other
//     than one whose own head is tip: then that bug gets one comment
//     instead, naming the tip and its failed checks (failureComment).
//
// Both file through failureFile, which finds what's filed first. A write
// GitHub refuses with a 422 (errFailureRefused) is warned of once
// (storyWarnOnce), and isn't an error, so the check is posted anyway and
// the tip isn't checked again. Any other failure is returned.
func (r *Runs) tipFile(ctx context.Context, story *github.Snapshot, branch, tip string, f tipFiling) error {
	d := r.Daemon
	a, n := d.Step.Applier, story.Number
	pri := "p" + strconv.Itoa(priority(story))
	var err error
	if f.Rule2 != "" {
		body, rerr := renderFailureHuman(a.Owner, a.Repo, n, pri, branch, tip, f.Rule2, a.Notify)
		if rerr != nil {
			return fmt.Errorf("write the human task's body: %w", rerr)
		}
		_, err = d.failureFile(ctx, failureSpec{Story: story, Branch: branch, Tip: tip, Human: true, Title: failureHumanTitle(n, tip), Body: body})
	} else if bug, ok := d.failureOpenBug(n, tip); ok {
		err = d.failureComment(ctx, bug, tip, f.Comment)
	} else {
		_, err = d.failureFile(ctx, failureSpec{Story: story, Branch: branch, Tip: tip, Title: failureBugTitle(n, tip), Body: f.Bug})
	}
	if errors.Is(err, errFailureRefused) {
		d.storyWarnOnce(n, "failure:"+tip, "%s/%s#%d: its branch %s's failing tip %s isn't filed, so only its check is posted: %v",
			a.Owner, a.Repo, n, branch, tip, err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("the failing tip %s: %w", tip, err)
	}
	return nil
}

// tipRefile files the failure of tip, story's branch's tip, whose App
// issuedog/tip naming the branch is failure, with summary, its summary,
// escaped, when no open issue below the story holds it (failureHeld), as
// when a conflict bug whose own head is tip took it as a comment before
// its close (SPEC §7.5, When the branch moves under a failure's bug). It
// files through tipFile from summary, not from the checks run again: a
// human task when summary says the tip fails rule 2 (tipCheckRule2),
// else a bug, or a comment on an open failure's bug of the story. As
// failureFile finds what's filed first, and failureComment what's
// commented, a replay or a restart files nothing more, and a closed issue
// filed for the tip is reused.
func (r *Runs) tipRefile(ctx context.Context, story *github.Snapshot, branch, tip, summary string) error {
	a, n := r.Daemon.Step.Applier, story.Number
	logr.Infof("%s/%s#%d: its branch %s's tip %s has the App's %s as failure, which no open issue below it holds, so it's filed from the check",
		a.Owner, a.Repo, n, branch, tip, github.TipCheck)
	f := tipFiling{Bug: renderFailureBugCheck(n, "p"+strconv.Itoa(priority(story)), branch, tip, summary),
		Comment: renderFailureCommentCheck(branch, tip, summary)}
	if tipCheckRule2(summary) {
		f.Rule2 = failureCheckSummary(summary)
	}
	return r.tipFile(ctx, story, branch, tip, f)
}

// tipFailsText ends the first paragraph of a failing tip's check's
// summary (renderTipCheck), which rule 2's section follows when the tip
// fails it, as rule 2's failure stops the checks.
const tipFailsText = " It fails its checks."

// tipCheckRule2 reports whether summary, the summary of the App's
// issuedog/tip on a tip, says the tip fails rule 2: rule 2's section,
// headed as findingSection heads it, follows its first paragraph.
func tipCheckRule2(summary string) bool {
	return strings.Contains(summary, tipFailsText+"\n\n### Rule 2: ")
}

// tipMergeBasesDetail is rule 2's finding on a story branch's tip that
// doesn't have exactly one merge base with main's commit main, as err,
// verify.BaseOf's, says: the story then has no baseline (SPEC §10.1).
func tipMergeBasesDetail(main string, err error) string {
	return fmt.Sprintf("The tip doesn't have exactly one merge base with main's %s, so the story has no baseline: %v", main, err)
}

// tipPost posts the issuedog/tip check run on tip, story n's branch's tip,
// with conclusion and summary, an escaped text, naming branch in its
// external_id (tipCheckID), titled for its conclusion, with its details
// URL linking the story (SPEC §10.4). It never posts issuedog/verify. It's
// checked first: it reads the App's issuedog/tip checks on tip, and posts
// none when the newest naming branch has that conclusion already
// (tipChecked), so a replay, or a restart after a crash, posts one. Either
// way the tip is then judged with conclusion (Daemon.tips). Step 4's
// checks post it (Runs.tipJudge), and so does step 2's carried check on
// the App's merge (tipCarry).
func (d *Daemon) tipPost(ctx context.Context, n int, branch, tip, conclusion, summary string) error {
	a := d.Step.Applier
	runs, err := a.Client.CheckRuns(ctx, a.Owner, a.Repo, tip, github.TipCheck)
	if err != nil {
		return fmt.Errorf("read the tip's checks: %w", err)
	}
	if c, ok := tipChecked(runs, a.Client.AppID(), branch); ok && c.Conclusion == conclusion {
		logr.Debugf("%s/%s#%d: its branch %s's tip %s has the App's %s as %s already", a.Owner, a.Repo, n, branch, tip, github.TipCheck, conclusion)
		d.tipJudge(branch, tip, conclusion)
		return nil
	}
	title := tipPassTitle
	if conclusion != checkSuccess {
		title = tipFailTitle
	}
	run, err := a.Client.PostCheck(ctx, a.Owner, a.Repo, github.TipCheck, github.NewCheckRun{HeadSHA: tip, Conclusion: conclusion,
		Title: title, Summary: summary, DetailsURL: waitLink(a.Owner, a.Repo, n, state.BodyID), ExternalID: tipCheckID(branch)})
	if err != nil {
		return fmt.Errorf("check the tip: %w", err)
	}
	d.tipJudge(branch, tip, conclusion)
	logr.Infof("%s/%s#%d: its branch %s's tip %s has %s as %s, check run %d", a.Owner, a.Repo, n, branch, tip, github.TipCheck, conclusion, run.ID)
	return nil
}

// renderTipCheck is the summary of the issuedog/tip check on tip, story's
// branch's tip (SPEC §10.4), escaped (SPEC §5.1), and cut to
// checkSummaryMax, ending in "…", as GitHub refuses a longer summary. It
// names the tip, the branch, in a code span (checkCode), the story, and
// base, the story's baseline, or says it has none, when base is "". A pass
// then gives each command's result. A failure gives each failed check a
// section, in the order checked, as findingsText does: rule 2's, then rule
// 1's, from cmds, then rules 3 and 7, each detail and output cut to its
// last findingChars characters and fenced, and at most findingCommands
// failed commands.
func renderTipCheck(story int, branch, tip, base string, fs []verify.Finding, cmds []verify.CommandResult) string {
	intro := fmt.Sprintf("issuedog checked `%s`, the tip of %s for story #%d, against the story's baseline, `main` at `%s`.", tip, checkCode(branch), story, base)
	if base == "" {
		intro = fmt.Sprintf("issuedog checked `%s`, the tip of %s for story #%d, which has no one merge base with `main`, so no baseline.", tip, checkCode(branch), story)
	}
	if len(fs) == 0 && commandsFailed(cmds) == 0 {
		return cutText(github.Escape(intro+" The checks passed.\n\n"+tipResults(cmds)), checkSummaryMax)
	}
	parts := []string{intro + tipFailsText}
	for _, f := range fs {
		if f.Rule == 2 {
			parts = append(parts, findingSection(f))
		}
	}
	if s := commandsSection(cmds); s != "" {
		parts = append(parts, s)
	}
	for _, f := range fs {
		if f.Rule != 2 {
			parts = append(parts, findingSection(f))
		}
	}
	return cutText(github.Escape(strings.Join(parts, "\n\n")), checkSummaryMax)
}

// tipResults is a passing tip's results, as a table: each of
// verify.commands, in a code span, with its result, as a PR's Results
// gives them (prResults), then rules 2, 3 and 7, the only other rules a
// tip gets.
func tipResults(results []verify.CommandResult) string {
	rows := []string{"| Check | Result |", "|---|---|"}
	for _, r := range results {
		cmd := strings.ReplaceAll(checkCode(defuseRefs(firstChars(r.Command, commandChars))), "|", `\|`)
		rows = append(rows, "| "+cmd+" | pass |")
	}
	rows = append(rows, "| Rules 2, 3 and 7 | pass |")
	return strings.Join(rows, "\n")
}
