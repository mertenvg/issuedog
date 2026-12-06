package daemon_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/logr/v2"
)

// What a run's result shows of Claude Code's structured output and its
// usage-limit text is observed from it (SPEC §16, #1003).

// turnsOut is okOut, valid output, after turns turns.
func turnsOut(turns int) string {
	return strings.Replace(okOut, `"is_error":false,`, fmt.Sprintf(`"is_error":false,"num_turns":%d,`, turns), 1)
}

// evidenceRig is a rig with a recorder, whose stage is agent's.
func evidenceRig(t *testing.T, agent string) (*rig, *evidence.Recorder) {
	t.Helper()
	f := newFake(t)
	interview(f)
	g := newRig(t, f, newOrigin(t), t.TempDir())
	g.stage.agent = agent
	rec := &evidence.Recorder{}
	g.d.Step.Evidence = rec
	return g, rec
}

// recorded is rec's records, as key, result and summary.
func recorded(rec *evidence.Recorder) []string {
	var got []string
	for _, r := range rec.Records() {
		got = append(got, fmt.Sprintf("%s %s: %s", r.Key, r.Result, r.Summary))
	}
	return got
}

func TestRunEvidence(t *testing.T) {
	t.Parallel()
	reset := githubtest.Start.Add(time.Hour)
	for name, tt := range map[string]struct {
		agent string
		out   string
		exit  int
		want  []string
	}{
		"planner valid": {agent: "planner", out: turnsOut(10), want: []string{
			`planner-schema-unions confirmed: a planner run with subtype "success" returned structured output valid against its schema`}},
		"planner schema error": {agent: "planner", exit: 1,
			out:  `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: tools.0.input_schema: oneOf is not supported"}`,
			want: []string{`planner-schema-unions refuted: a planner run failed with subtype "error_during_execution" and an API error naming its schema`}},
		"planner 400 naming input_schema": {agent: "planner", exit: 1,
			out:  `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"tools.0.custom.input_schema: input_schema does not support oneOf, allOf, or anyOf at the top level\"}}"}`,
			want: []string{`planner-schema-unions refuted: a planner run failed with subtype "error_during_execution" and an API error naming its schema`}},
		"planner 400 naming a schema": {agent: "planner", exit: 1,
			out:  `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 invalid_request_error: JSON Schema is invalid"}`,
			want: []string{`planner-schema-unions refuted: a planner run failed with subtype "error_during_execution" and an API error naming its schema`}},
		"planner 400 naming a union": {agent: "planner", exit: 1,
			out:  `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 invalid_request_error: oneOf is not supported here"}`,
			want: []string{`planner-schema-unions refuted: a planner run failed with subtype "error_during_execution" and an API error naming its schema`}},
		"planner bare 400": {agent: "planner", exit: 1,
			out: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 invalid_request_error"}`},
		"planner 400 over the context limit": {agent: "planner", exit: 1,
			out: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"prompt is too long: 215000 tokens > 200000 maximum\"}}"}`},
		"planner 400 for a bad parameter": {agent: "planner", exit: 1,
			out: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"max_tokens: Field required\"}}"}`},
		"planner other failure": {agent: "planner", out: failOut, exit: 1},
		"planner number containing 400": {agent: "planner", exit: 1,
			out: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"rate limited after 1400 tokens"}`},
		"planner API error with a number containing 400": {agent: "planner", exit: 1,
			out: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 4001 retried after 1400 tokens"}`},
		"planner schema named for another reason": {agent: "planner", exit: 1,
			out: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"could not read the schema file"}`},
		"planner API error naming another schema": {agent: "planner", exit: 1,
			out: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 500 the response schema was unexpected"}`},
		"interviewer valid": {out: turnsOut(10)},
		"long run": {out: turnsOut(60), want: []string{
			"json-schema-long-run confirmed: a clarifying run of 60 turns with the schema and skipped permissions returned valid structured output"}},
		"long planner run": {agent: "planner", out: turnsOut(50), want: []string{
			`planner-schema-unions confirmed: a planner run with subtype "success" returned structured output valid against its schema`,
			"json-schema-long-run confirmed: a clarifying run of 50 turns with the schema and skipped permissions returned valid structured output"}},
		"long invalid run": {out: strings.Replace(invalidOut, `"is_error":false,`, `"is_error":false,"num_turns":60,`, 1)},
		"retries": {out: `{"type":"result","subtype":"error_max_structured_output_retries","is_error":true,"num_turns":7,"result":"Could not produce valid output."}`,
			want: []string{"structured-output-retries confirmed: a clarifying run ended with the subtype error_max_structured_output_retries after 7 turns"}},
		"usage limit": {out: limitOut("error_during_execution", reset), exit: 1, want: []string{
			fmt.Sprintf("usage-limit-text confirmed: a failed run's text matched usage_limit.pattern: Claude usage limit reached|%d", reset.Unix())}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, rec := evidenceRig(t, tt.agent)
			g.claude(tt.out, tt.exit)
			if err := g.work(1); err != nil {
				t.Fatal(err)
			}
			if g.runs() != 1 {
				t.Fatalf("claude ran %d times; want once", g.runs())
			}
			if got := recorded(rec); !slices.Equal(got, tt.want) {
				t.Errorf("records = %q; want %q", got, tt.want)
			}
		})
	}
}

// A saved result is observed on resume as a run's is, with no run.
func TestResumeEvidence(t *testing.T) {
	t.Parallel()
	reset := githubtest.Start.Add(time.Hour)
	for name, tt := range map[string]struct {
		out  string
		want string
	}{
		"long run": {turnsOut(70),
			"json-schema-long-run confirmed: a clarifying run of 70 turns with the schema and skipped permissions returned valid structured output"},
		"usage limit": {limitOut("error_during_execution", reset),
			fmt.Sprintf("usage-limit-text confirmed: a failed run's text matched usage_limit.pattern: Claude usage limit reached|%d", reset.Unix())},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			answer := interview(f)
			root := t.TempDir()
			saveRun(t, root, "saved", tt.out, answer)
			g := newRig(t, f, newOrigin(t), root)
			rec := &evidence.Recorder{}
			g.d.Step.Evidence = rec
			g.claude(failOut, 1)
			if err := g.work(1); err != nil {
				t.Fatal(err)
			}
			if got := recorded(rec); g.runs() != 0 || !slices.Equal(got, []string{tt.want}) {
				t.Errorf("after %d runs, records = %q; want no run, and %q", g.runs(), got, tt.want)
			}
		})
	}
}

// A planner run, or a long run, after planner-schema-unions and
// json-schema-long-run have a record tells the recorder nothing more of
// them, so it logs no warning of a key recorded already (#1231).
func TestRunEvidenceRecordedOnce(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	g, rec := evidenceRig(t, "planner")
	loaded := []evidence.Record{
		{Key: "planner-schema-unions", Result: evidence.Confirmed, Summary: "an earlier planner run"},
		{Key: "json-schema-long-run", Result: evidence.Confirmed, Summary: "an earlier long run"},
	}
	rec.Load(loaded)
	g.claude(turnsOut(60), 0)
	stop := logtest.Capture(t, logr.W)
	err := g.work(1)
	logs := stop()
	if err != nil {
		t.Fatal(err)
	}
	if g.runs() != 1 {
		t.Fatalf("claude ran %d times; want once", g.runs())
	}
	if strings.Contains(logs, "already") {
		t.Errorf("logs = %q; want no warning of a key recorded already", logs)
	}
	if got := rec.Records(); !slices.Equal(got, loaded) {
		t.Errorf("records = %+v; want only the loaded %+v", got, loaded)
	}
}
