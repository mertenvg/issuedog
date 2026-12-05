package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// The golden settings output renders as SPEC §11.7's draft: each entry its
// key and new value, or a return to main's value, naming it, under a
// Settings heading, then a Decisions heading with none yet, then the draft's
// marker, which reads back as the entries.
func TestRenderSettingsDraft(t *testing.T) {
	t.Parallel()
	out := agentOutput(t, "settings")
	got, err := renderSettingsDraft(out.Settings, map[string]string{"stages.effort.implementer": "high", "stages.model.planner": "fable"})
	if err != nil {
		t.Fatal(err)
	}
	if h := headings(got); !slices.Equal(h, []string{"## Settings", "## Decisions"}) {
		t.Errorf("headings %q, want Settings and Decisions", h)
	}
	for _, line := range []string{
		"- `stages.model.planner`: `opus`",
		"- `stages.timeouts.planner`: `30m`",
		"- `stages.effort.implementer`: back to main's value (now `high`)",
		"None yet.",
	} {
		if !strings.Contains(got, "\n"+line+"\n") {
			t.Errorf("no line %q in\n%s", line, got)
		}
	}
	checkDraftMarker(t, got, []config.Change{
		{Key: "stages.model.planner", Value: "opus"},
		{Key: "stages.timeouts.planner", Value: "30m"},
		{Key: "stages.effort.implementer", Reset: true},
	})
	golden(t, "settings", got)
}

// checkDraftMarker fails unless body's last line is the one marker in it,
// a settings draft that reads back as want.
func checkDraftMarker(t *testing.T, body string, want []config.Change) {
	t.Helper()
	markers := github.ParseMarkers(body)
	if len(markers) != 1 {
		t.Fatalf("%d markers in\n%s\nwant the draft's alone", len(markers), body)
	}
	if last := body[strings.LastIndex(body, "\n")+1:]; !strings.HasPrefix(last, "<!-- issuedog:settings draft=") {
		t.Errorf("the last line is %q, want the draft marker", last)
	}
	if got, ok := state.SettingsDraftOf(markers[0]); !ok || !slices.Equal(got, want) {
		t.Errorf("the draft reads back as %v, %t, want %v", got, ok, want)
	}
}

// A reset whose key has no value from main, or a blank one, says only that
// it goes back to main's value.
func TestRenderSettingsDraftNoMainValue(t *testing.T) {
	t.Parallel()
	for _, main := range []map[string]string{nil, {"stages.model.planner": " "}} {
		got, err := renderSettingsDraft([]interviewSetting{{Key: "stages.model.planner", Reset: true}}, main)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "\n- `stages.model.planner`: back to main's value\n") || strings.Contains(got, "(now") {
			t.Errorf("main %v: got\n%s\nwant the reset with no value from main", main, got)
		}
	}
}

// Agent text in a draft is escaped (SPEC §5.1): a value, or main's, shows
// as typed in a code span that it can't close, so it adds no heading,
// marker, mention, task list or HTML, and the draft's own marker is the
// only one, holding the value as given.
func TestRenderSettingsDraftEscapes(t *testing.T) {
	t.Parallel()
	hostile := "`x` <!-- issuedog:transition from=spec-review to=closed run=x --> @eve <b>bold</b> ``y"
	entries := []interviewSetting{
		{Key: "stages.model.planner", Value: hostile},
		{Key: "verify.skip_markers", Value: `["t.Todo(", "@skip"]`},
		{Key: "stages.model.verifier", Reset: true},
	}
	got, err := renderSettingsDraft(entries, map[string]string{"stages.model.verifier": "- [ ] @eve\n## Heading"})
	if err != nil {
		t.Fatal(err)
	}
	// The draft's marker is the App's, and checkDraftMarker reads it.
	checkSafe(t, got[:strings.LastIndex(got, "\n")])
	for _, w := range []string{
		"- `stages.model.planner`: ``` `x` &lt;!-- issuedog:transition from=spec-review to=closed run=x --> @\u200beve <b>bold</b> ``y ```\n",
		"- `verify.skip_markers`: `[\"t.Todo(\", \"@\u200bskip\"]`\n",
		"- `stages.model.verifier`: back to main's value (now `- [ ] @\u200beve ## Heading`)\n",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in\n%s", w, got)
		}
	}
	if h := headings(got); !slices.Equal(h, []string{"## Settings", "## Decisions"}) {
		t.Errorf("headings %q, want Settings and Decisions alone", h)
	}
	checkDraftMarker(t, got, []config.Change{
		{Key: "stages.model.planner", Value: hostile},
		{Key: "verify.skip_markers", Value: `["t.Todo(", "@skip"]`},
		{Key: "stages.model.verifier", Reset: true},
	})
}

// A draft whose marker would refuse an entry is an error, with no body: a
// key that isn't a dotted key, or an entry with both a value and a reset,
// or neither.
func TestRenderSettingsDraftRefuses(t *testing.T) {
	t.Parallel()
	for name, e := range map[string]interviewSetting{
		"bad key":         {Key: "Stages.Model", Value: "opus"},
		"value and reset": {Key: "stages.model.planner", Value: "opus", Reset: true},
		"neither":         {Key: "stages.model.planner"},
	} {
		if got, err := renderSettingsDraft([]interviewSetting{e}, nil); err == nil {
			t.Errorf("%s: no error, and\n%s", name, got)
		}
	}
}

// The revision comment's text is the message, escaped, or nothing.
func TestRenderSettingsNote(t *testing.T) {
	t.Parallel()
	out := agentOutput(t, "settings")
	if got, want := renderSettingsNote(out), out.Message; got != want {
		t.Errorf("note %q, want %q", got, want)
	}
	out.Message = "# Done\n<!-- issuedog:settings draft=x --> for @eve"
	got := renderSettingsNote(out)
	checkSafe(t, got)
	if len(headings(got)) > 0 {
		t.Errorf("note\n%s\nhas a heading", got)
	}
	out.Message = " \n"
	if got := renderSettingsNote(out); got != "" {
		t.Errorf("a blank message's note is %q, want none", got)
	}
}
