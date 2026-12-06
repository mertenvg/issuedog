package daemon_test

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/state"
)

// settingsRecord is a comment body carrying the settings record of set.
func settingsRecord(t *testing.T, text string, set []config.Override) string {
	t.Helper()
	m, err := state.SettingsRecordMarker(set)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := github.FormatMarker(m)
	if err != nil {
		t.Fatal(err)
	}
	return text + "\n\n" + marker
}

// A start restores the installation overrides from the newest closed
// settings request whose App comment carries a record, before its first
// pass's stage work: the planner's run on that pass takes the overridden
// model. A newer closed issue with the settings label whose record isn't
// the App's is passed over, as is an older one's record.
func TestSettingsRestoreWholeRun(t *testing.T) {
	p := newPlanRun(t)
	f := p.f
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	older := f.AddIssue(wholeRunOwner, "Run the planner on haiku", "Please.", "settings")
	f.AddComment(older, app, settingsRecord(t, "Applied.", []config.Override{
		{Key: "stages.model.planner", Value: "haiku", Issue: older, By: wholeRunOwner, At: at}}))
	f.CloseBy(older, app)
	f.Advance(time.Minute)
	applied := f.AddIssue(wholeRunOwner, "Run the planner on opus", "Please.", "settings")
	f.AddComment(applied, app, settingsRecord(t, "Applied.", []config.Override{
		{Key: "stages.model.planner", Value: "opus", Issue: applied, By: wholeRunOwner, At: at}}))
	f.CloseBy(applied, app)
	f.Advance(time.Minute)
	forged := f.AddIssue(wholeRunOwner, "Run the planner on sonnet", "Please.", "settings")
	f.AddComment(forged, wholeRunOwner, settingsRecord(t, "Applied, says I.", []config.Override{
		{Key: "stages.model.planner", Value: "haiku", Issue: forged, By: wholeRunOwner, At: at}}))
	f.CloseBy(forged, wholeRunOwner)

	p.outputs(plGolden(t, "story-plan"))
	p.n = f.AddIssue(wholeRunOwner, "Refuse expired quotes", "Booking refuses an expired quote.", "type:story")
	f.AddLabel(p.n, wholeRunOwner, "stage:planning")

	stop := logtest.Capture(t, logr.All)
	p.pass()
	logs := stop()
	if p.runs() != 1 {
		t.Fatalf("%d claude runs on the first pass; want the planner's", p.runs())
	}
	if got := p.flags(1)["--model"]; got != "opus" {
		t.Errorf("the planner's run: --model %q; want opus, from #%d's record", got, applied)
	}
	if got := p.d.Overrides(); len(got) != 1 || got[0].Key != "stages.model.planner" || got[0].Value != "opus" || got[0].Issue != applied {
		t.Errorf("Overrides() = %+v; want #%d's", got, applied)
	}
	want := fmt.Sprintf("o/r#%d: restored 1 installation settings override: stages.model.planner=opus (#%d)", applied, applied)
	if !strings.Contains(logs, want) {
		t.Errorf("logs %q; want %q", logs, want)
	}
}

// A start with no closed settings request carrying the App's record logs
// that it found none, and the runs take main's config.
func TestSettingsRestoreNone(t *testing.T) {
	p := newPlanRun(t)
	f := p.f
	forged := f.AddIssue(wholeRunOwner, "Run the planner on opus", "Please.", "settings")
	f.AddComment(forged, wholeRunOwner, settingsRecord(t, "Applied, says I.", []config.Override{
		{Key: "stages.model.planner", Value: "opus", Issue: forged, By: wholeRunOwner, At: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}}))
	f.CloseBy(forged, wholeRunOwner)
	p.outputs(plGolden(t, "story-plan"))
	p.n = f.AddIssue(wholeRunOwner, "Refuse expired quotes", "Booking refuses an expired quote.", "type:story")
	f.AddLabel(p.n, wholeRunOwner, "stage:planning")

	stop := logtest.Capture(t, logr.All)
	p.pass()
	logs := stop()
	p.plannerFlags(1)
	if got := p.d.Overrides(); got != nil {
		t.Errorf("Overrides() = %+v; want none", got)
	}
	if want := "o/r: no closed settings request has a settings record, so no installation settings overrides apply"; !strings.Contains(logs, want) {
		t.Errorf("logs %q; want %q", logs, want)
	}
}

// This part is #1015: whole runs of a settings request against the fakes,
// on the planner's whole-run rig (planner_run_test.go), so the digest and
// assignment are on: from an untyped issue mertenvg files, which triage
// admits, through the interviewer's draft, to its close, and what follows.

// settingsRunConfig is main's config for a settings request's whole run:
// the planner's whole run's, with the implementer's effort high, as the
// golden draft names it (testdata/interview/settings.md).
var settingsRunConfig = strings.Replace(planRunConfig, "stages: {model: {planner: sonnet}}",
	"stages: {model: {planner: sonnet}, effort: {implementer: high}}", 1)

// settingsRunSection is the digest's installation settings section, then
// its identity marker, with the golden draft applied by #1 on the fake's
// first day.
const settingsRunSection = "\n\nInstallation settings in force, over main's config:\n" +
	"- `stages.model.planner` = `opus`, set by #1 on 2026-01-01\n" +
	"- `stages.timeouts.planner` = `30m`, set by #1 on 2026-01-01\n\n" +
	"<!-- issuedog:digest -->"

// newSettingsRun files the settings request, #1, untyped and with no
// labels, by mertenvg, with main's config settingsRunConfig, and runs two
// passes: triage admits it in the first, which creates the digest, #2,
// and the interviewer's run on it, whose output is out, in the second.
// Each run after them prints outs, in order.
func newSettingsRun(t *testing.T, out map[string]any, outs ...map[string]any) *planRun {
	t.Helper()
	p := newPlanRun(t)
	p.o.commit(config.Path, settingsRunConfig)
	p.n = p.f.AddIssue(wholeRunOwner, "Run the planner on opus", "Please run the planner on opus, with a longer timeout.")
	if err := os.WriteFile(p.path("claude", "out.1"), []byte(triageOut("handle", true, "It asks to change a setting.", "Planner on opus.")), 0o644); err != nil {
		t.Fatal(err)
	}
	p.iterate("triage", 1, "POST /issues", "POST /graphql", "PATCH /issues/2", "POST /issues/1/comments", "POST /issues/1/labels")
	p.labels("triage", "stage:clarifying")
	p.outputs(append([]map[string]any{out}, outs...)...)
	p.pass()
	if p.runs() != 2 {
		t.Fatalf("the draft: %d claude runs in all; want triage's and the interviewer's", p.runs())
	}
	if p.digest() != 2 {
		t.Fatalf("the digest is #%d; want #2", p.digest())
	}
	return p
}

// draft checks that the request's newest comment is revision rev of its
// draft, by the interviewer's run k, with the settings label, at
// spec-review, and returns the comment.
func (p *planRun) draft(step string, rev, k int) github.Comment {
	p.t.Helper()
	p.labels(step, "settings", "stage:spec-review")
	cs := p.comments()
	c := cs[len(cs)-1]
	move := fmt.Sprintf("<!-- issuedog:transition from=clarifying to=spec-review kind=settings rev=%d ", rev)
	if c.Author.Login != app || !strings.Contains(c.Body, move) || !strings.Contains(c.Body, fmt.Sprintf(" run=run%d ", k)) ||
		!strings.HasSuffix(c.Body, fmt.Sprintf("<!-- issuedog:revision rev=%d body=%s -->", rev, state.BodyHash(p.f.State().Issues[p.n-1].Body))) {
		p.t.Fatalf("%s: the newest comment, by %s, =\n%s\nwant revision %d of the draft, by run%d", step, c.Author.Login, c.Body, rev, k)
	}
	return c
}

// noSettings checks that no installation overrides are in force and the
// digest has no installation settings section.
func (p *planRun) noSettings(step string) {
	p.t.Helper()
	if got := p.d.Overrides(); got != nil {
		p.t.Errorf("%s: Overrides() = %+v; want none", step, got)
	}
	if body := p.f.State().Issues[p.digest()-1].Body; strings.Contains(body, "Installation settings") {
		p.t.Errorf("%s: the digest's body =\n%s\nwant no installation settings section", step, body)
	}
}

// TestSettingsWholeRun: the settings request is drafted from the golden
// output, a settings move to spec-review, which the digest lists. mertenvg's
// 👍 applies it: the body gets its Decisions lines, and it closes as
// completed with the record of the whole set. The next pass's reload
// applies the set, and the planner's run on a story filed then gets
// --model opus, the override, over main's sonnet. The digest lists the
// set, and a restart, a new daemon on the same fakes, restores it on its
// first pass, with the digest's body left as it is.
func TestSettingsWholeRun(t *testing.T) {
	p := newSettingsRun(t, setOut())
	f := p.f
	if body := f.State().Issues[0].Body; body != setDraft(t, "run2") {
		t.Errorf("the draft: body =\n%s\nwant\n%s", body, setDraft(t, "run2"))
	}
	rev := p.draft("the draft", 1, 2)
	p.iterate("the draft listed", 2, "PATCH /issues/2", "POST /issues/1/assignees")
	p.waiting("the draft listed", []string{"#1 Approval p2 1"}, wholeRunOwner)
	p.noSettings("the draft")
	p.quiet("the draft")

	f.AddReaction(rev.ID, wholeRunOwner, "+1")
	stop := logtest.Capture(t, logr.All)
	p.pass()
	logs := stop()
	if is := f.State().Issues[0]; !is.Closed || droppedReason(t, f, 1) != "completed" {
		t.Errorf("the approval: closed %t, as %q; want closed as completed", is.Closed, droppedReason(t, f, 1))
	}
	if body := f.State().Issues[0].Body; !strings.Contains(body, "- D1. Applied `stages.model.planner`=`opus`, approved by "+wholeRunOwner+" at 2026-01-01T") {
		t.Errorf("the approval: body =\n%s\nwant its Decisions lines", body)
	}
	closing := p.comments()[len(p.comments())-1]
	var record []config.Override
	for _, m := range github.ParseMarkers(closing.Body) {
		if set, ok := state.SettingsRecordOf(m); ok {
			record = set
		}
	}
	if !strings.HasPrefix(closing.Body, "Revision 1 of the settings draft is approved, by "+wholeRunOwner+"'s 👍, and applied:\n\n") ||
		!strings.Contains(closing.Body, " to=closed ") || len(record) != 2 ||
		record[0].Key != "stages.model.planner" || record[0].Value != "opus" || record[0].Issue != 1 || record[0].By != wholeRunOwner ||
		record[1].Key != "stages.timeouts.planner" || record[1].Value != "30m" {
		t.Errorf("the approval: the closing comment =\n%s\nwant the close, with the record of the planner's model and timeout set by #1", closing.Body)
	}
	if got := p.d.Overrides(); !reflect.DeepEqual(got, record) {
		t.Errorf("the approval: Overrides() = %+v; want the record's %+v", got, record)
	}
	set := "2 installation settings overrides: stages.model.planner=opus (#1), stages.timeouts.planner=30m (#1)"
	if !strings.Contains(logs, "o/r#1: applied the settings draft: "+set) {
		t.Errorf("the approval: logs %q; want the applied set", logs)
	}
	digest := f.State().Issues[1].Body
	if !strings.HasSuffix(digest, settingsRunSection) {
		t.Errorf("the approval: the digest's body =\n%s\nwant it to end with%s", digest, settingsRunSection)
	}
	if got := digestRunItems(digest); len(got) != 0 {
		t.Errorf("the approval: the digest's items %q; want none", got)
	}

	p.outputs(plGolden(t, "story-plan"))
	story := f.AddIssue(wholeRunOwner, "Refuse expired quotes", "Booking refuses an expired quote.", "type:story")
	f.AddLabel(story, wholeRunOwner, "stage:planning")
	stop = logtest.Capture(t, logr.All)
	p.pass()
	logs = stop()
	if !strings.Contains(logs, "o/r: applying "+set) {
		t.Errorf("the next pass: logs %q; want the reload to apply the set", logs)
	}
	if p.runs() != 3 {
		t.Fatalf("the next pass: %d claude runs in all; want the planner's on #%d", p.runs(), story)
	}
	var l daemon.Lease
	if err := json.Unmarshal([]byte(p.file("lease.3")), &l); err != nil || l.Issue != story || l.Stage != state.Planning {
		t.Errorf("run 3's lease = %+v (%v); want the planner's on #%d", l, err, story)
	}
	if got := p.flags(3)["--model"]; got != "opus" {
		t.Errorf("the planner's run on #%d: --model %q; want opus, the override", story, got)
	}
	if digest = f.State().Issues[1].Body; !strings.HasSuffix(digest, settingsRunSection) {
		t.Errorf("the next pass: the digest's body =\n%s\nwant it to end with%s", digest, settingsRunSection)
	}

	stop = logtest.Capture(t, logr.All)
	p.start(t, f)
	p.pass()
	logs = stop()
	if got := p.d.Overrides(); !reflect.DeepEqual(got, record) {
		t.Errorf("the restart: Overrides() = %+v; want the record's %+v", got, record)
	}
	if !strings.Contains(logs, "o/r#1: restored "+set) {
		t.Errorf("the restart: logs %q; want the restored set", logs)
	}
	if got := f.State().Issues[1].Body; got != digest {
		t.Errorf("the restart: the digest's body =\n%s\nwant it as it was\n%s", got, digest)
	}
}

// TestSettingsWholeRunRefused: a draft naming a protected key is refused,
// and the request closed as not planned, with no settings label, the
// key named, nothing in force, and no installation settings section on
// the digest.
func TestSettingsWholeRunRefused(t *testing.T) {
	out := setOut()
	out["settings"] = []map[string]any{{"key": "stages.model.planner", "value": "opus"}, {"key": "verify.commands", "value": "[make evil]"}}
	p := newSettingsRun(t, out)
	f := p.f
	if is := f.State().Issues[0]; !is.Closed || droppedReason(t, f, 1) != "not_planned" {
		t.Errorf("closed %t, as %q; want closed as not planned", is.Closed, droppedReason(t, f, 1))
	}
	p.labels("the refusal", "stage:clarifying")
	if got := newestComment(f, 1); !strings.HasPrefix(got, "This settings request names settings that change only through `.issuedog/config.yaml` on main, "+
		"so nothing in this request is applied, and I've closed it:\n\n- `verify.commands`\n\n") || !strings.Contains(got, " kind=settings") {
		t.Errorf("the refusal =\n%s\nwant it to name verify.commands alone, on a settings move", got)
	}
	p.noSettings("the refusal")
	p.iterate("the refusal's labels", 2, "POST /issues/1/labels", "DELETE /issues/1/labels/stage:clarifying")
	p.labels("the refusal's labels", "stage:discarded")
	p.quiet("the refusal")
	p.noSettings("the refusal")
}

// TestSettingsWholeRunInvalid: a draft whose value main's config rejects,
// a planner model models.allowed doesn't hold, is drafted, as the
// interviewer only refuses protected keys, but mertenvg's 👍 applies
// nothing: it's sent back to clarifying with main's reason, and the
// interviewer drafts it again, as revision 2.
func TestSettingsWholeRunInvalid(t *testing.T) {
	out := setOut()
	out["settings"] = []map[string]any{{"key": "stages.model.planner", "value": "gpt-9"}}
	out["message"] = "The planner runs on gpt-9."
	p := newSettingsRun(t, out, setOut())
	f := p.f
	rev := p.draft("the draft", 1, 2)
	f.AddReaction(rev.ID, wholeRunOwner, "+1")
	p.pass()
	cs := p.comments()
	back := cs[len(cs)-2]
	if back.Author.Login != app || !strings.HasPrefix(back.Body, "Revision 1 of the settings draft is approved, by "+wholeRunOwner+"'s 👍, but I didn't apply it, "+
		"because `main`'s config with these settings applied fails: ") || !strings.Contains(back.Body, `"gpt-9" is not in models.allowed`) ||
		!strings.Contains(back.Body, "<!-- issuedog:transition from=spec-review to=clarifying ") {
		t.Errorf("the send-back, by %s, =\n%s\nwant it back to clarifying with main's reason", back.Author.Login, back.Body)
	}
	if f.State().Issues[0].Closed || p.runs() != 3 {
		t.Errorf("closed %t, with %d runs; want it open, drafted again by a third run", f.State().Issues[0].Closed, p.runs())
	}
	p.draft("the second draft", 2, 3)
	p.noSettings("the second draft")
}

// TestSettingsRestoreReadsOnlyRecorded: a start reads no closed settings
// request whose comments, as its first poll lists them, hold no App
// record, however new: the refused one, whose App comment has none, and
// the one whose record isn't the App's. It reads the newest with an App
// record and restores its set.
func TestSettingsRestoreReadsOnlyRecorded(t *testing.T) {
	p := newPlanRun(t)
	f := p.f
	applied := f.AddIssue(wholeRunOwner, "Run the planner on opus", "Please.", "settings")
	f.AddComment(applied, app, settingsRecord(t, "Applied.", []config.Override{
		{Key: "stages.model.planner", Value: "opus", Issue: applied, By: wholeRunOwner, At: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}}))
	f.CloseBy(applied, app)
	f.Advance(time.Minute)
	var passed []int
	for range 3 {
		refused := f.AddIssue(wholeRunOwner, "Change the protected keys", "Please.", "settings")
		f.AddComment(refused, app, "Refused.\n\n<!-- issuedog:transition from=clarifying to=closed reason=not_planned cmd=settings-refused -->")
		f.CloseBy(refused, app)
		f.Advance(time.Minute)
		passed = append(passed, refused)
	}
	forged := f.AddIssue(wholeRunOwner, "Run the planner on sonnet", "Please.", "settings")
	f.AddComment(forged, wholeRunOwner, settingsRecord(t, "Applied, says I.", []config.Override{
		{Key: "stages.model.planner", Value: "haiku", Issue: forged, By: wholeRunOwner, At: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}}))
	f.CloseBy(forged, wholeRunOwner)
	passed = append(passed, forged)

	from := len(f.Requests())
	stop := logtest.Capture(t, logr.All)
	p.pass()
	logs := stop()
	if got := p.d.Overrides(); len(got) != 1 || got[0].Value != "opus" || got[0].Issue != applied {
		t.Errorf("Overrides() = %+v; want #%d's", got, applied)
	}
	if want := fmt.Sprintf("o/r#%d: restored 1 installation settings override", applied); !strings.Contains(logs, want) {
		t.Errorf("logs %q; want %q", logs, want)
	}
	read := false
	for _, r := range f.Requests()[from:] {
		if r.Method != "GET" {
			continue
		}
		read = read || r.Path == fmt.Sprintf("/issues/%d", applied)
		for _, n := range passed {
			if r.Path == fmt.Sprintf("/issues/%d", n) {
				t.Errorf("the start read #%d, which has no App record: %+v", n, r)
			}
		}
	}
	if !read {
		t.Errorf("the start never read #%d, which has the App's record", applied)
	}
}
