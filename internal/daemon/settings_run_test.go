package daemon_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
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
