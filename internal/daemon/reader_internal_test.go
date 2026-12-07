package daemon

import (
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/state"
)

// A reader command must be one line that parses to one of the ten
// commands with a valid argument. One that doesn't fit the stage is still
// valid, as it's rejected later, and /revise's notes are the whole comment.
// An ambiguous verdict needs two or more distinct names of the ten, and an
// unknown field fails.
func TestReaderDecode(t *testing.T) {
	t.Parallel()
	const body = "  Please change the scope.\n\nAnd the tests.  "
	for _, tt := range []struct {
		name, raw string
		stage     state.Stage
		ok        bool
		want      state.Command
	}{
		{"priority", `{"verdict":"command","command":"/priority p1","more":false,"reason":"r"}`, state.Ready, true,
			state.Command{Name: "priority", Arg: "p1", Text: "p1"}},
		{"bad priority", `{"verdict":"command","command":"/priority p9","reason":"r"}`, state.Ready, false, state.Command{}},
		{"unknown", `{"verdict":"command","command":"/frobnicate","reason":"r"}`, state.Ready, false, state.Command{}},
		{"extra argument", `{"verdict":"command","command":"/approve now","reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"two lines", `{"verdict":"command","command":"/approve\n/hold","reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"not a command", `{"verdict":"command","command":"approve","reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"glued", `{"verdict":"command","command":"/approve.","reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"verifier model", `{"verdict":"command","command":"/model verifier opus","reason":"r"}`, state.Ready, true,
			state.Command{Name: "model", Arg: "verifier opus", Text: "verifier opus"}},
		{"wrong stage", `{"verdict":"command","command":"/approve","reason":"r"}`, state.Ready, true, state.Command{Name: "approve"}},
		{"revise", `{"verdict":"command","command":"/revise","more":true,"reason":"r"}`, state.SpecReview, true,
			state.Command{Name: "revise", Arg: "Please change the scope.", Text: "Please change the scope.\n\nAnd the tests."}},
		{"no command", `{"verdict":"command","reason":"r"}`, state.Ready, false, state.Command{}},
		{"ambiguous", `{"verdict":"ambiguous","candidates":["approve","revise"],"reason":"r"}`, state.SpecReview, true, state.Command{}},
		{"one candidate", `{"verdict":"ambiguous","candidates":["approve"],"reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"repeated candidate", `{"verdict":"ambiguous","candidates":["approve","approve"],"reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"unknown candidate", `{"verdict":"ambiguous","candidates":["approve","merge"],"reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"none", `{"verdict":"none","reason":"r"}`, state.SpecReview, true, state.Command{}},
		{"none with command", `{"verdict":"none","command":"/hold","reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"unknown verdict", `{"verdict":"maybe","reason":"r"}`, state.SpecReview, false, state.Command{}},
		{"unknown field", `{"verdict":"none","reason":"r","extra":1}`, state.SpecReview, false, state.Command{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := readerDecode([]byte(tt.raw))
			if err == nil && out.Verdict == readerCommandVerdict {
				var cmd state.Command
				cmd, err = readerCommand(out, body, tt.stage)
				if err == nil && (cmd.Name != tt.want.Name || cmd.Arg != tt.want.Arg || cmd.Text != tt.want.Text) {
					t.Errorf("command = %+v; want %+v", cmd, tt.want)
				}
				if err == nil && cmd.Check(tt.stage) != nil && tt.name != "wrong stage" {
					t.Errorf("Check(%s) = %v; want nil", tt.stage, cmd.Check(tt.stage))
				}
			}
			if (err == nil) != tt.ok {
				t.Errorf("err = %v; want ok %t", err, tt.ok)
			}
		})
	}
	if _, err := readerCommand(readerOutput{Verdict: readerNoneVerdict}, body, state.Ready); err == nil {
		t.Error("readerCommand on a none verdict = nil error; want one")
	}
}

// The reader's ten commands are the known commands, with the prompt's.
func TestReaderCommandsKnown(t *testing.T) {
	t.Parallel()
	if len(readerCommands) != 10 {
		t.Fatalf("readerCommands has %d; want 10", len(readerCommands))
	}
	for _, c := range readerCommands {
		if _, known := state.CommandStages(c.name); !known {
			t.Errorf("/%s isn't a known command", c.name)
		}
	}
	if _, known := state.CommandStages("frobnicate"); known {
		t.Error("CommandStages(frobnicate) is known; want not")
	}
}

// The reply to a reading that applies says how to undo or follow up each
// command, and names the candidates of an ambiguous one as a list.
func TestReaderApplied(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"/priority p1":  "Read as `/priority p1`. Post another `/priority` to change it.",
		"/model sonnet": "Read as `/model sonnet`. Post another `/model` to change it.",
		"/effort high":  "Read as `/effort high`. Post another `/effort` to change it.",
		"/hold":         "Read as `/hold`. Post `/resume` to end the hold.",
		"/resume":       "Read as `/resume`. Post `/hold` to hold it again.",
		"/approve":      "Read as `/approve`. The revision is approved and the issue moves on; at the next review stage `/revise <notes>` sends it back.",
		"/revise":       "Read as `/revise`, with this whole comment as the notes.",
		"/ignore":       "Read as `/ignore`. Post `/track` to bring this issue into the pipeline.",
		"/done":         "Read as `/done`.",
		"/track":        "Read as `/track`.",
	} {
		name, _, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
		if got := readerApplied(line, name); got != want {
			t.Errorf("readerApplied(%q) = %q; want %q", line, got, want)
		}
	}
	if got := readerOr([]string{"a", "b", "c"}); got != "a, b or c" {
		t.Errorf("readerOr = %q; want a, b or c", got)
	}
}
