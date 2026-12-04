package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/verify"
)

// This file is step 4's check on main's tip (SPEC §7.5, §8.1, §10.4): each
// new commit of main, whoever made it, gets verify.commands, and its
// issuedog/tip check says the result, naming main in its external_id, as
// a story branch's tip's names its branch (tip.go). Main gets no rules: it
// has no baseline, and no diff of a task's or a story's.

// mainBranch is main's name, as its issuedog/tip check names it
// (tipCheckID).
const mainBranch = "main"

// Titles of the issuedog/tip check the App posts on main's tip (SPEC
// §10.4).
const (
	mainPassTitle = "issuedog checked main's tip"
	mainFailTitle = "main's tip fails its checks"
)

// mainJudged reports whether tip is main's tip as the daemon last judged
// or read it (Daemon.mainTip), so it isn't checked again.
func (d *Daemon) mainJudged(tip string) bool {
	return tip != "" && d.mainTip.Tip == tip
}

// mainFails reports whether main's current tip, as the pass's sync left
// it, is judged failure (Daemon.mainTip). A tip not judged yet, as a new
// one, or one with no check after a restart, doesn't fail.
func (d *Daemon) mainFails() bool {
	return d.mainTip.Tip != "" && d.mainTip.Conclusion == checkFailure
}

// mainTipCheck is step 4's check on main's tip (SPEC §7.5, §8.1), which
// Work runs before any stage run, so the commands never overlap a claude
// run, and reports whether it ran the commands: one tip a pass. It checks
// nothing with no Commands, or no verify.commands configured.
//
// Main's tip is its commit in the bare clone, as the pass's sync left it,
// at no request. A tip judged already (mainJudged) is skipped, so an
// unchanged main costs nothing. A new one forgets the old judgment first,
// so mainFails speaks of the current tip. Then the App's issuedog/tip
// checks on the tip are read, one request: the newest naming main
// (tipChecked), as after a restart, judges the tip, and nothing runs.
// Otherwise verify.commands run on the tip in a fresh checkout, named by a
// new ID, every one even after one fails, and the tip's check is posted
// (mainPost): success when every command passes, and failure otherwise.
// A failing tip files its failure first (mainFailure), so the check
// stands as the record of the filing. A failure to read the bare repo, to
// run the commands, or to file the failure, is an error, and posts
// nothing, so the next pass checks the tip again.
func (r *Runs) mainTipCheck(ctx context.Context) (bool, error) {
	d := r.Daemon
	if r.Commands == nil || r.mainTipOff || d.Config == nil || len(d.Config.Verify.Commands) == 0 {
		return false, nil
	}
	a := d.Step.Applier
	tip, err := d.Clone.Resolve(ctx, mainBranch)
	if err != nil {
		return false, fmt.Errorf("read main: %w", err)
	}
	if d.mainJudged(tip) {
		logr.Debugf("%s/%s: main's tip %s is judged %s already, so it isn't checked again", a.Owner, a.Repo, tip, d.mainTip.Conclusion)
		return false, nil
	}
	d.mainTip = tipJudged{}
	runs, err := a.Client.CheckRuns(ctx, a.Owner, a.Repo, tip, github.TipCheck)
	if err != nil {
		return false, fmt.Errorf("main's tip %s: read its checks: %w", tip, err)
	}
	if c, ok := tipChecked(runs, a.Client.AppID(), mainBranch); ok {
		d.mainTip = tipJudged{Tip: tip, Conclusion: c.Conclusion}
		logr.Debugf("%s/%s: main's tip %s has the App's %s naming it as %s already, so nothing runs",
			a.Owner, a.Repo, tip, github.TipCheck, c.Conclusion)
		return false, nil
	}
	results, err := r.Commands.Run(ctx, r.newID(), tip, d.Config.Verify.Commands)
	if err != nil {
		return true, fmt.Errorf("main's tip %s: rule 1: %w", tip, err)
	}
	conclusion := checkSuccess
	if failed := commandsFailed(results); failed > 0 {
		conclusion = checkFailure
		logr.Infof("%s/%s: main's tip %s fails its checks, in %d commands", a.Owner, a.Repo, tip, failed)
		if err := d.mainFailure(ctx, tip, results); err != nil {
			return true, fmt.Errorf("main's tip %s: %w", tip, err)
		}
	} else {
		logr.Infof("%s/%s: main's tip %s passes its checks", a.Owner, a.Repo, tip)
	}
	if err := d.mainPost(ctx, tip, conclusion, renderMainTipCheck(tip, results)); err != nil {
		return true, fmt.Errorf("main's tip %s: post its check: %w", tip, err)
	}
	return true, nil
}

// mainPost posts the issuedog/tip check run on tip, main's tip, with
// conclusion and summary, naming main in its external_id, titled for
// main's tip and its conclusion, with its details URL linking the commit,
// as tipPost posts a story branch's (tipPostAs), and judges the tip
// (Daemon.mainTip).
func (d *Daemon) mainPost(ctx context.Context, tip, conclusion, summary string) error {
	a := d.Step.Applier
	title := mainPassTitle
	if conclusion != checkSuccess {
		title = mainFailTitle
	}
	who := fmt.Sprintf("%s/%s: main's tip %s", a.Owner, a.Repo, tip)
	link := fmt.Sprintf("https://github.com/%s/%s/commit/%s", a.Owner, a.Repo, tip)
	if err := d.tipPostAs(ctx, who, mainBranch, tip, conclusion, title, summary, link); err != nil {
		return err
	}
	d.mainTip = tipJudged{Tip: tip, Conclusion: conclusion}
	return nil
}

// renderMainTipCheck is the summary of the issuedog/tip check on tip,
// main's tip (SPEC §10.4), escaped (SPEC §5.1), and cut to
// checkSummaryMax, ending in "…", as GitHub refuses a longer summary. It
// names the tip, and gives each command's result, as a table. A failure
// then gives rule 1's section, as renderTipCheck does: each failed
// command's output cut to its last findingChars characters and fenced, and
// at most findingCommands failed commands.
func renderMainTipCheck(tip string, cmds []verify.CommandResult) string {
	intro := fmt.Sprintf("issuedog checked `%s`, the tip of `main`.", tip)
	if commandsFailed(cmds) == 0 {
		return cutText(github.Escape(intro+" The checks passed.\n\n"+strings.Join(commandRows(cmds), "\n")), checkSummaryMax)
	}
	parts := []string{intro + " It fails its checks.", strings.Join(commandRows(cmds), "\n"), commandsSection(cmds)}
	return cutText(github.Escape(strings.Join(parts, "\n\n")), checkSummaryMax)
}
