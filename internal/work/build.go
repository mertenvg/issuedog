package work

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/node"
	"github.com/mertenvg/issuedog/internal/verify"
	"github.com/mertenvg/issuedog/internal/workspace"
	"github.com/mertenvg/logr/v2"
)

// build is one build pass on a leaf, under the node's lock: implement,
// check, review, and open or update the pull request (docs/work.md).
// Nothing is written when the pass is cancelled or hits the usage limit.
func (l *Loop) build(ctx context.Context, number int, nodes map[int]*node.Node) (bool, error) {
	return true, l.buildPass(ctx, number, nodes)
}

func (l *Loop) buildPass(ctx context.Context, number int, nodes map[int]*node.Node) error {
	// Read the node again now that it is locked: a turn may have changed
	// it since the pass listed it.
	n, err := forge.Node(ctx, l.Forge, l.AppSlug, number)
	if err != nil {
		return err
	}
	if !ready(n) || !covered(n, nodes) {
		return nil
	}
	set, err := l.Settings(ctx)
	if err != nil {
		return err
	}
	if err := l.Bench.Sync(ctx); err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	base, ok, err := l.Bench.Tip(ctx, set.BaseBranch)
	if err != nil || !ok {
		return fmt.Errorf("the base branch %s: found=%v: %w", set.BaseBranch, ok, err)
	}
	branch, err := l.branch(ctx, n)
	if err != nil {
		return err
	}
	tip, exists, err := l.Bench.Tip(ctx, branch)
	if err != nil {
		return fmt.Errorf("the branch %s: %w", branch, err)
	}
	start := base
	merge := false
	if exists {
		start = tip
		if merge, err = l.Bench.Conflicts(ctx, base, tip); err != nil {
			return fmt.Errorf("merge check: %w", err)
		}
	}

	rec := &n.Summary.Record
	attempt, covers := rec.Attempt, rec.Covers
	rec.Step = node.Build
	rec.Attempt++
	// The merge queue records the approval again for the head this pass
	// ends on, once that head has passed: an approval stands through the
	// daemon's own commits (docs/merging.md, Keeping an approval).
	rec.Covers = ""
	parent := parentView(n, nodes)
	id := l.NewID()

	review, reviewers, err := l.reviewText(ctx, rec.PR)
	if err != nil {
		return err
	}
	raw, head, err := l.Bench.Run(ctx, Run{
		ID: id + "-build", Kind: BuildRun, Start: start, Target: base,
		Prompt: buildPrompt(n, parent, set.Commands, lastFindings(n), review, merge),
		System: BuildSystem, Schema: BuildSchema,
	})
	if stop, err := halted(ctx, err); stop {
		return err
	}
	if err != nil {
		// The cause goes to the log: it may hold what a public comment
		// mustn't, and the comment alone tells nobody why.
		logr.Errorf("work pass: #%d: the build run failed: %v", n.Number, err)
		return l.fail(ctx, n, set, "The build run failed or returned something I couldn't read. The daemon's log has the cause.")
	}
	var report Report
	if err := parse(raw, BuildSchema, &report); err != nil {
		return l.fail(ctx, n, set, "The build run returned something I couldn't read.")
	}
	if len(report.Needs) > 0 {
		return l.hold(ctx, n, set, report.Needs, attempt, covers)
	}
	if strings.TrimSpace(report.Blocked) != "" {
		return l.fail(ctx, n, set, "The implementer couldn't do the work: "+strings.TrimSpace(report.Blocked))
	}
	if head == base {
		return l.fail(ctx, n, set, "The implementer committed nothing.")
	}
	// Keep the work, passing or not, so the next pass goes on from it.
	old := ""
	if exists {
		old = tip
	}
	pushed := head != tip
	if pushed {
		if err := l.Bench.Push(ctx, head, branch, old); err != nil {
			return l.broke(ctx, n, set, "push the branch", fmt.Errorf("push %s: %w", branch, err))
		}
	}

	rec.Step = node.Verify
	results, err := l.Bench.Check(ctx, id+"-check", head, set.Commands)
	if stop, err := halted(ctx, err); stop {
		return err
	}
	if err != nil {
		return l.broke(ctx, n, set, "run the verify commands", fmt.Errorf("verify commands: %w", err))
	}
	failed := failures(results)
	if len(failed) > 0 {
		return l.fail(ctx, n, set, "The verify commands failed:\n\n"+strings.Join(failed, "\n\n"))
	}

	filed, err := l.filed(ctx, n)
	if err != nil {
		return l.broke(ctx, n, set, "read the follow-ups filed already", err)
	}
	schema := VerifySchema
	if set.AppURL != "" {
		schema = VerifyAppSchema
	}
	var shots string
	raw, shots, err = l.Bench.Run(ctx, Run{
		ID: id + "-verify", Kind: VerifyRun, Start: head, Target: base,
		Prompt: verifyPrompt(n, parent, base, filed, set.AppURL, set.Attention), System: VerifySystem, Schema: schema,
		AppURL: set.AppURL,
	})
	if stop, err := halted(ctx, err); stop {
		return err
	}
	var notReady *verify.AppNotReadyError
	if errors.As(err, &notReady) {
		return l.fail(ctx, n, set, appFindings(notReady))
	}
	var verdict Verdict
	if err == nil {
		err = parse(raw, schema, &verdict)
	}
	if err != nil {
		logr.Errorf("work pass: #%d: the verifier run failed: %v", n.Number, err)
		return l.fail(ctx, n, set, "The verifier run failed or returned something I couldn't read. The daemon's log has the cause.")
	}
	if blocking := verdict.Blocking(); len(blocking) > 0 {
		return l.fail(ctx, n, set, "The verifier found:\n\n- "+strings.Join(blocking, "\n- "))
	}

	if shots != head {
		// The screenshots that changed, which the bench committed on head as
		// the App. They differ from what the verify commands and the
		// verifier checked only under .issuedog/screenshots/, so nothing
		// runs again for them (docs/work.md, Screenshots).
		if err := l.Bench.Push(ctx, shots, branch, head); err != nil {
			return l.broke(ctx, n, set, "push the screenshots", fmt.Errorf("push %s: %w", branch, err))
		}
		head = shots
	}
	if err := l.open(ctx, n, set, base, head, branch, report, verdict.Flows, verdict.Attention, pushed, reviewers); err != nil {
		return l.broke(ctx, n, set, "open the pull request and post its check", err)
	}
	// The follow-ups come last, after the record says the leaf is in
	// review: a failure here is logged and the pass isn't run again, which
	// would have the verifier word them anew and file them twice.
	if err := l.followUps(ctx, n, len(filed), verdict.Followups); err != nil {
		logr.Errorf("work pass: #%d: %v", n.Number, err)
	}
	return nil
}

// hold makes the leaf blocked by the issues the implementer says its work
// needs merged first, and says so on the leaf once. The pass counts as no
// attempt: the record's attempt and covers go back to attempt and covers,
// their values before the pass, and nothing it committed is pushed. The
// work loop then skips the leaf until they close (docs/work.md, A build
// pass). An entry that is the leaf, its parent, a closed issue, a pull
// request or one that doesn't exist fails the pass, with findings that name
// it. Any other fault reading an entry is returned before anything is
// written, as a failed read of the settings is, so the record on GitHub
// keeps its attempt count.
func (l *Loop) hold(ctx context.Context, n *node.Node, set Settings, needs []string, attempt int, covers string) error {
	var by []int
	var wrong []string
	seen := map[int]bool{}
	for _, e := range needs {
		num, err := strconv.Atoi(strings.TrimPrefix(e, "#"))
		if err != nil || seen[num] {
			continue // the schema allows only #N, so err is a repeat at most
		}
		seen[num] = true
		if num == n.Number {
			wrong = append(wrong, fmt.Sprintf("#%d is this leaf itself.", num))
			continue
		}
		if num == n.Parent {
			wrong = append(wrong, fmt.Sprintf("#%d is this leaf's parent.", num))
			continue
		}
		snap, err := l.Forge.Snapshot(ctx, num)
		if stop, err := halted(ctx, err); stop {
			return err
		}
		switch {
		case errors.Is(err, forge.ErrNoIssue):
			wrong = append(wrong, fmt.Sprintf("#%d doesn't exist.", num))
		case errors.Is(err, github.ErrPullRequest):
			wrong = append(wrong, fmt.Sprintf("#%d is a pull request, not an issue.", num))
		case errors.Is(err, github.ErrTransferred):
			wrong = append(wrong, fmt.Sprintf("#%d was moved to another repo.", num))
		case err != nil:
			// A fault that may pass: the pass ends before anything is
			// written, so it counts no attempt, and a later pass tries
			// the leaf again.
			return fmt.Errorf("read the needed #%d: %w", num, err)
		case snap.Closed:
			wrong = append(wrong, fmt.Sprintf("#%d is closed, so its work is on the base branch or won't be.", num))
		default:
			by = append(by, num)
		}
	}
	if len(wrong) > 0 {
		return l.fail(ctx, n, set, "The implementer named issues it needs merged first that can't hold this leaf:\n\n- "+strings.Join(wrong, "\n- "))
	}
	for _, b := range by {
		if err := l.Forge.Block(ctx, n.Number, b); err != nil {
			return l.broke(ctx, n, set, "mark the leaf blocked by the issues it needs", fmt.Errorf("block #%d by #%d: %w", n.Number, b, err))
		}
	}
	rec := &n.Summary.Record
	rec.Attempt, rec.Covers = attempt, covers
	refs := make([]string, len(by))
	for i, b := range by {
		refs[i] = "#" + strconv.Itoa(b)
	}
	them, when := "them", "they close"
	if len(by) == 1 {
		them, when = "it", "it closes"
	}
	body := fmt.Sprintf("This leaf needs %s merged first. I've marked it blocked by %s and will build it once %s.", and(refs), them, when)
	if _, err := l.Forge.Comment(ctx, n.Number, body); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	return l.save(ctx, n)
}

// broke records a pass that the daemon itself couldn't finish, after the
// implementer's run: a step of its own failed, as when GitHub refuses a
// write. It counts as a failed pass, so the leaf is tried MaxAttempts times
// and then a human is asked, where returning the error would run the
// implementer and the verifier again on every pass, for ever, and hold
// every other leaf back. The cause goes to the log, not the comment, as it
// may hold what a public comment mustn't. A stop or the usage limit is
// passed on as it is.
func (l *Loop) broke(ctx context.Context, n *node.Node, set Settings, step string, err error) error {
	if stop, herr := halted(ctx, err); stop {
		return herr
	}
	logr.Errorf("work pass: #%d: %v", n.Number, err)
	return l.fail(ctx, n, set, "The work was done, but I couldn't "+step+". That is a fault on my side or GitHub's, not in the change. The daemon's log has the cause.")
}

// reviewText is what humans said on the leaf's pull request, oldest first,
// for the implementer of a rebuild, and who said it: each login once, in the
// order they first spoke. It is "" and nil when the pull request has none.
func (l *Loop) reviewText(ctx context.Context, pr int) (string, []string, error) {
	if pr == 0 {
		return "", nil, nil
	}
	reviews, err := l.Forge.Reviews(ctx, pr)
	if err != nil {
		return "", nil, fmt.Errorf("read the reviews of #%d: %w", pr, err)
	}
	comments, err := l.Forge.PRComments(ctx, pr)
	if err != nil {
		return "", nil, fmt.Errorf("read the comments of #%d: %w", pr, err)
	}
	roles, err := l.Roles(ctx)
	if err != nil {
		return "", nil, err
	}
	// Only an owner's or a codeowner's words reach the implementer: on a
	// public repo anyone can comment on a pull request. Edited words are
	// their last editor's, as in a thread (node.ThreadEvents): anyone with
	// write access can edit another's, and must not borrow their role. An
	// editor GitHub doesn't name is nobody's, so those words are dropped.
	may := func(a github.Author, e github.Edit) (string, bool, error) {
		if !e.At.IsZero() {
			a = e.By
		}
		if a.Type != "User" {
			return "", false, nil
		}
		role, err := roles.Role(ctx, a.Login)
		return a.Login, role >= authority.Codeowner, err
	}
	type spoke struct {
		who string
		at  time.Time
	}
	var parts []string
	var spoken []spoke
	for _, r := range reviews {
		who, ok, err := may(r.Author, r.Edit)
		if err != nil {
			return "", nil, err
		}
		if ok && strings.TrimSpace(r.Body) != "" {
			parts = append(parts, fmt.Sprintf("@%s (%s): %s", who, r.State, strings.TrimSpace(r.Body)))
			spoken = append(spoken, spoke{who, r.At})
		}
	}
	for _, c := range comments {
		who, ok, err := may(c.Author, c.Edit)
		if err != nil {
			return "", nil, err
		}
		if !ok {
			continue
		}
		where := ""
		if c.Path != "" {
			where = " on `" + c.Path + "`"
		}
		parts = append(parts, fmt.Sprintf("@%s%s: %s", who, where, strings.TrimSpace(c.Body)))
		spoken = append(spoken, spoke{who, c.At})
	}
	slices.SortStableFunc(spoken, func(a, b spoke) int { return a.at.Compare(b.at) })
	var who []string
	for _, s := range spoken {
		if !slices.Contains(who, s.who) {
			who = append(who, s.who)
		}
	}
	return clip(strings.Join(parts, "\n\n")), who, nil
}

// recheck runs the verify commands on a pull request's head after the merge
// queue merged the base branch into it. The change itself is the one the
// verifier and the human saw, so only the commands run again.
func (l *Loop) recheck(ctx context.Context, number int) (bool, error) {
	n, err := forge.Node(ctx, l.Forge, l.AppSlug, number)
	if err != nil {
		return false, err
	}
	rec := &n.Summary.Record
	if !needsRecheck(n) {
		return false, nil
	}
	set, err := l.Settings(ctx)
	if err != nil {
		return false, err
	}
	if err := l.Bench.Sync(ctx); err != nil {
		return false, fmt.Errorf("sync: %w", err)
	}
	branch, err := l.branch(ctx, n)
	if err != nil {
		return false, err
	}
	tip, ok, err := l.Bench.Tip(ctx, branch)
	if err != nil {
		return false, fmt.Errorf("the branch %s: %w", branch, err)
	}
	if !ok || tip != rec.Covers {
		return false, nil // the branch moved again; the merge queue sorts it out
	}
	results, err := l.Bench.Check(ctx, l.NewID()+"-check", tip, set.Commands)
	if stop, err := halted(ctx, err); stop {
		return true, err
	}
	if err != nil {
		return true, fmt.Errorf("verify commands: %w", err)
	}
	if failed := failures(results); len(failed) > 0 {
		// The base branch moved, so the count of passes starts again.
		rec.Attempt = 1
		return true, l.fail(ctx, n, set, "After the base branch was merged in, the verify commands failed:\n\n"+strings.Join(failed, "\n\n"))
	}
	if err := l.Forge.Passed(ctx, tip, "The verify commands passed after the base branch was merged in."); err != nil {
		return true, fmt.Errorf("post the check: %w", err)
	}
	rec.Passed = tip
	return true, l.save(ctx, n)
}

// failures are the failed commands' reports, each with its output.
func failures(results []verify.CommandResult) []string {
	var failed []string
	for _, r := range results {
		if f := r.Failure(); f != "" {
			out := strings.ReplaceAll(strings.TrimSpace(r.Output), "```", "'''")
			failed = append(failed, fmt.Sprintf("`%s`: %s\n\n```\n%s\n```", r.Command, f, out))
		}
	}
	return failed
}

// appFindings is the report of an app that didn't answer before the
// verifier run, with the end of its output.
func appFindings(e *verify.AppNotReadyError) string {
	why := fmt.Sprintf("didn't answer within %s", e.Timeout)
	if e.Exited {
		why = "exited before it answered"
	}
	out := strings.ReplaceAll(strings.TrimSpace(e.Output), "```", "'''")
	return fmt.Sprintf("The app at %s %s. The end of its output:\n\n```\n%s\n```", e.URL, why, out)
}

// halted reports whether a pass must end without writing: it was cancelled,
// or a run hit the usage limit.
func halted(ctx context.Context, err error) (bool, error) {
	if ctx.Err() != nil {
		return true, nil
	}
	if errors.Is(err, ErrUsageLimit) {
		return true, err
	}
	return false, err
}

// fail records a pass whose checks failed: the findings go on the thread
// for the next pass, and after MaxAttempts passes on one revision a human
// is asked how to go on. A leaf with an open pull request gets a comment
// there that links the findings (docs/work.md, Verifying a leaf).
func (l *Loop) fail(ctx context.Context, n *node.Node, set Settings, findings string) error {
	rec := &n.Summary.Record
	rec.Step = node.Build
	marker, err := github.FormatMarker(github.Marker{Kind: FindingsKind, Fields: map[string]string{
		"rev": strconv.Itoa(rec.Rev), "attempt": strconv.Itoa(rec.Attempt),
	}})
	if err != nil {
		return fmt.Errorf("format findings marker: %w", err)
	}
	body := fmt.Sprintf("Build pass %d of %d didn't pass.\n\n%s", rec.Attempt, set.MaxAttempts, github.Escape(clip(findings)))
	if rec.Attempt >= set.MaxAttempts {
		roles, err := l.Roles(ctx)
		if err != nil {
			return err
		}
		askees, err := roles.Approvers(ctx, n.Summary.Agreement.Paths)
		if err != nil {
			return err
		}
		q := fmt.Sprintf("The build didn't pass its checks in %d passes on revision %d. How should I go on: try again, change the plan, or drop this?", rec.Attempt, rec.Rev)
		n.Summary.Agreement.Questions = append(n.Summary.Agreement.Questions, q)
		body += "\n\nI've stopped trying. " + q
		var add []string
		for _, a := range askees {
			if !slices.Contains(n.Assignees, a) {
				add = append(add, a)
			}
		}
		if len(add) > 0 {
			if err := l.Forge.Assign(ctx, n.Number, add, nil); err != nil {
				return fmt.Errorf("assign: %w", err)
			}
		}
		rec.Asked = askees
	}
	id, err := l.Forge.Comment(ctx, n.Number, body+"\n\n"+marker)
	if err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	if err := l.save(ctx, n); err != nil {
		return err
	}
	// The leaf's open pull request links the findings, so its reviewers
	// see the pass failed. It comes after the save, so a failure here
	// doesn't have the pass's findings posted twice.
	if rec.PR == 0 {
		return nil
	}
	pr, err := l.Forge.PR(ctx, rec.PR)
	if err != nil {
		return fmt.Errorf("read pull request #%d: %w", rec.PR, err)
	}
	if !pr.Open {
		return nil
	}
	note := fmt.Sprintf("Build pass %d of %d didn't pass. The findings are on the issue: %s.", rec.Attempt, set.MaxAttempts, l.Forge.CommentURL(n.Number, id))
	if rec.Attempt >= set.MaxAttempts {
		note += " I've stopped trying and asked there how to go on."
	}
	if _, err := l.Forge.Comment(ctx, rec.PR, note); err != nil {
		return fmt.Errorf("comment the findings' link on #%d: %w", rec.PR, err)
	}
	return nil
}

// MaxFindings bounds the findings a comment holds, in bytes; the end is
// kept, as a command's failure is at the end of its output.
const MaxFindings = 12 << 10

func clip(s string) string {
	if len(s) <= MaxFindings {
		return s
	}
	cut := len(s) - MaxFindings
	for cut < len(s) && s[cut]&0xC0 == 0x80 {
		cut++
	}
	return "[the start is cut]\n" + s[cut:]
}

// save writes the node's summary and puts its labels right.
func (l *Loop) save(ctx context.Context, n *node.Node) error {
	body, err := n.Summary.Render()
	if err != nil {
		return err
	}
	if err := l.Forge.EditComment(ctx, n.SummaryID, body); err != nil {
		return fmt.Errorf("edit the summary: %w", err)
	}
	if add, remove := n.StepLabels(); len(add)+len(remove) > 0 {
		if err := l.Forge.Label(ctx, n.Number, add, remove); err != nil {
			return fmt.Errorf("label: %w", err)
		}
	}
	return nil
}

// open opens the leaf's pull request, or updates the one it has, assigns it
// to the people who can approve it, comments on the files the attention
// rules match and on those the verifier's looks name, and labels it,
// shows the verifier's screenshots of flows on it, posts the check, and
// moves the node to Review
// (docs/merging.md, The pull request). On a pull request that was open
// already, a pass that pushed new commits then says on it what they change
// and for whose review: reviewers, the logins whose words the implementer
// was given.
func (l *Loop) open(ctx context.Context, n *node.Node, set Settings, base, head, branch string, report Report, flows []Flow, looks []Look, pushed bool, reviewers []string) error {
	rec := &n.Summary.Record
	title := n.Summary.Agreement.PRTitle
	changed, err := l.Bench.Changed(ctx, base, head)
	if err != nil {
		return fmt.Errorf("changed paths: %w", err)
	}
	// The screenshots are the daemon's, not the change's, so they ask
	// nobody's approval.
	changed = slices.DeleteFunc(changed, func(p string) bool { return strings.HasPrefix(p, workspace.ScreenshotsDir+"/") })
	body := PRBody(n, report, set.Commands, len(flows) > 0, ClaudeConfig(changed))

	updated := false
	if rec.PR != 0 {
		pr, err := l.Forge.PR(ctx, rec.PR)
		if err != nil {
			return err
		}
		updated = pr.Open
		if !pr.Open {
			rec.PR = 0
		} else if pr.Title != title || pr.Body != body {
			if err := l.Forge.EditPR(ctx, rec.PR, title, body); err != nil {
				return fmt.Errorf("edit the pull request: %w", err)
			}
		}
	}
	if rec.PR == 0 {
		pr, err := l.Forge.OpenPR(ctx, branch, set.BaseBranch, title, body)
		if err != nil {
			return fmt.Errorf("open the pull request: %w", err)
		}
		rec.PR = pr
	}

	roles, err := l.Roles(ctx)
	if err != nil {
		return err
	}
	approvers, err := roles.Approvers(ctx, changed)
	if err != nil {
		return err
	}
	// The pull request is assigned, not the issue (docs/merging.md).
	if len(approvers) > 0 {
		if err := l.Forge.Assign(ctx, rec.PR, approvers, nil); err != nil {
			return fmt.Errorf("assign the pull request: %w", err)
		}
	}
	if err := l.attention(ctx, n, rec.PR, base, head, set.Attention, looks, changed); err != nil {
		return err
	}
	if err := l.screens(ctx, n, rec.PR, head, flows); err != nil {
		return err
	}
	if err := l.Forge.Passed(ctx, head, "The verify commands and the verifier's review passed."); err != nil {
		return fmt.Errorf("post the check: %w", err)
	}
	if updated && pushed {
		if _, err := l.Forge.Comment(ctx, rec.PR, pushedNote(rec.Attempt, report, reviewers)); err != nil {
			return fmt.Errorf("comment what the pass pushed: %w", err)
		}
	}
	rec.Step, rec.Passed = node.Review, head
	return l.save(ctx, n)
}

// pushedNote is the comment on a pull request that a pass updated: what its
// commits change, from the implementer's report, and the reviewers whose
// words it was given, if any.
func pushedNote(attempt int, report Report, reviewers []string) string {
	whose := ""
	if len(reviewers) > 0 {
		at := make([]string, len(reviewers))
		for i, r := range reviewers {
			at[i] = "@" + r
		}
		whose = " for the review by " + and(at)
	}
	return fmt.Sprintf("Build pass %d pushed new commits%s: %s", attempt, whose, oneLine(report.What))
}

// and joins words as a sentence lists them: "a", "a and b", "a, b and c".
func and(words []string) string {
	if len(words) <= 1 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// ScreensKind is the kind of the marker in the pull request's comment that
// shows the verifier's screenshots: <!-- issuedog:screens -->.
const ScreensKind = "screens"

// screens writes the comment on the pull request that shows the screenshot
// of each flow the verifier went through, by its URL at head, with the
// flow's name and verdict. It edits the comment an earlier pass wrote,
// found by its marker, and writes nothing when that comment says it all
// already, or when there are no flows (docs/merging.md, The pull request).
func (l *Loop) screens(ctx context.Context, n *node.Node, pr int, head string, flows []Flow) error {
	if len(flows) == 0 {
		return nil
	}
	marker, err := github.FormatMarker(github.Marker{Kind: ScreensKind})
	if err != nil {
		return fmt.Errorf("format the screens marker: %w", err)
	}
	var b strings.Builder
	b.WriteString("The verifier's screenshots of the flows it went through:\n\n")
	for _, f := range flows {
		verdict := "✓"
		if !f.Passed {
			verdict = "✗"
		}
		name := mdEscape(oneLine(f.Name))
		fmt.Fprintf(&b, "%s **%s** ![%s](%s)\n\n", verdict, name, name, l.Forge.BlobURL(head, f.Screenshot))
	}
	body := b.String() + marker
	comments, err := l.Forge.PRComments(ctx, pr)
	if err != nil {
		return fmt.Errorf("read the comments of #%d: %w", pr, err)
	}
	// The newest of the App's own: one someone else edited last is theirs.
	for _, c := range slices.Backward(comments) {
		if c.Path != "" || !n.IsApp(c.Author) || (!c.Edit.At.IsZero() && !n.IsApp(c.Edit.By)) ||
			!slices.ContainsFunc(github.ParseMarkers(c.Body), func(m github.Marker) bool { return m.Kind == ScreensKind }) {
			continue
		}
		if c.Body == body {
			return nil
		}
		if err := l.Forge.EditComment(ctx, c.ID, body); err != nil {
			return fmt.Errorf("edit the screenshots comment: %w", err)
		}
		return nil
	}
	if _, err := l.Forge.Comment(ctx, pr, body); err != nil {
		return fmt.Errorf("comment the screenshots: %w", err)
	}
	return nil
}

// mdEscape keeps the punctuation markdown reads in text, which is
// oneLine's, from being read as markdown, so a flow's name can't end the
// image's alt text or start a link of its own.
var mdEscape = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`,
	`<`, `\<`, `>`, `\>`, `!`, `\!`, `#`, `\#`, `|`, `\|`,
).Replace

// ClaudeConfig picks Claude's configuration out of a change's paths: every
// CLAUDE.md and CLAUDE.local.md and every file under a .claude/ directory,
// at any depth, and .mcp.json at the root (docs/config.md). They come
// sorted.
func ClaudeConfig(paths []string) []string {
	var config []string
	for _, p := range paths {
		elems := strings.Split(p, "/")
		last := elems[len(elems)-1]
		if p == ".mcp.json" || last == "CLAUDE.md" || last == "CLAUDE.local.md" || slices.Contains(elems[:len(elems)-1], ".claude") {
			config = append(config, p)
		}
	}
	slices.Sort(config)
	return config
}

// PRBody is a pull request's body: one line each for what, why and checks,
// a line that lists the Claude configuration files the change touches when
// there are any, then the line that closes the leaf on merge. screens is
// whether the verifier took screenshots of the app's flows.
func PRBody(n *node.Node, report Report, cmds []string, screens bool, config []string) string {
	why := firstSentence(n.Summary.Agreement.Outcome)
	if n.Parent != 0 {
		why += fmt.Sprintf(" (part of #%d)", n.Parent)
	}
	checks := make([]string, 0, len(cmds)+1)
	for _, c := range cmds {
		checks = append(checks, "`"+c+"` ✓")
	}
	checks = append(checks, "verifier review ✓")
	if screens {
		checks = append(checks, "screens ✓")
	}
	files := ""
	if len(config) > 0 {
		quoted := make([]string, len(config))
		for i, p := range config {
			quoted[i] = "`" + oneLine(p) + "`"
		}
		files = "**Claude configuration:** " + strings.Join(quoted, " · ") + "\n"
	}
	return fmt.Sprintf("**What:** %s\n**Why:** %s\n**Checks:** %s\n%s\nCloses #%d\n",
		oneLine(report.What), why, strings.Join(checks, " · "), files, n.Number)
}

func oneLine(s string) string { return github.Escape(strings.Join(strings.Fields(s), " ")) }

func firstSentence(s string) string {
	s = oneLine(s)
	if i := strings.Index(s, ". "); i >= 0 {
		return s[:i+1]
	}
	return s
}

// MaxFollowups bounds the follow-ups filed from one leaf, over all its
// passes. The verifier is told what was filed and asked not to repeat it,
// but only it can tell that two wordings are one defect; this bound holds
// when it doesn't.
const MaxFollowups = 6

// followUpFrom starts the body of a follow-up filed from leaf number, and
// is how the ones filed from it are found again.
func followUpFrom(number int) string {
	return fmt.Sprintf("A follow-up the verifier found while checking #%d. ", number)
}

// followUpParent is where the leaf's follow-ups go: its parent, or the leaf itself
// when it is a root.
func followUpParent(n *node.Node) int {
	if n.Parent != 0 {
		return n.Parent
	}
	return n.Number
}

// filed lists the follow-ups filed from the leaf already, open and closed,
// one line each with its number and title: the sub-issues the App opened
// whose body starts as a follow-up from this leaf does.
func (l *Loop) filed(ctx context.Context, n *node.Node) ([]string, error) {
	kids, err := l.Forge.Children(ctx, followUpParent(n))
	if err != nil {
		return nil, fmt.Errorf("list sub-issues: %w", err)
	}
	var out []string
	for _, k := range kids {
		snap, err := l.Forge.Snapshot(ctx, k.Number)
		if err != nil {
			return nil, fmt.Errorf("read sub-issue #%d: %w", k.Number, err)
		}
		if n.IsApp(snap.Author) && strings.HasPrefix(snap.Body, followUpFrom(n.Number)) {
			out = append(out, fmt.Sprintf("#%d: %s", k.Number, oneLine(snap.Title)))
		}
	}
	return out, nil
}

// followUps files each of the verifier's follow-ups as a sub-issue that
// waits for adoption: under the leaf's parent, or under the leaf itself
// when it is a root. One whose title a sub-issue there carries already
// isn't filed again, and no more than MaxFollowups are filed from one leaf,
// of which have were filed before (docs/failures.md, Follow-ups).
func (l *Loop) followUps(ctx context.Context, n *node.Node, have int, fs []Followup) error {
	if len(fs) == 0 {
		return nil
	}
	under := followUpParent(n)
	existing, err := l.Forge.Children(ctx, under)
	if err != nil {
		return fmt.Errorf("list sub-issues: %w", err)
	}
	marker, err := node.ChildMarker(node.ScopeOwn)
	if err != nil {
		return err
	}
	for _, f := range fs {
		title := strings.TrimSpace(f.Title)
		if slices.ContainsFunc(existing, func(c forge.Child) bool { return strings.TrimSpace(c.Title) == title }) {
			continue
		}
		if have >= MaxFollowups {
			logr.Warnf("work pass: #%d has %d follow-ups already; %q isn't filed", n.Number, have, title)
			continue
		}
		have++
		var b strings.Builder
		fmt.Fprintf(&b, "%sIt didn't block that change.\n\n### Outcome\n\n%s\n", followUpFrom(n.Number), github.Escape(strings.TrimSpace(f.Outcome)))
		if len(f.DoneWhen) > 0 {
			b.WriteString("\n### Done when\n\n")
			for _, d := range f.DoneWhen {
				b.WriteString("- " + oneLine(d) + "\n")
			}
		}
		b.WriteString("\nNothing is planned for this until an owner or a codeowner adopts it with a 👍 on this issue.\n\n" + marker + "\n")
		child, err := l.Forge.OpenChild(ctx, under, title, b.String())
		if err != nil {
			return fmt.Errorf("file follow-up %q: %w", title, err)
		}
		// It is about the leaf's change, which isn't on the base branch
		// until the leaf's pull request merges: adopted before that, it
		// would be built on a branch without the code it changes.
		if err := l.Forge.Block(ctx, child, n.Number); err != nil {
			return fmt.Errorf("block follow-up #%d by #%d: %w", child, n.Number, err)
		}
	}
	return nil
}
