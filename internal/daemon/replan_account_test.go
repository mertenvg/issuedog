package daemon

import (
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// accountSlug is the App of the round account's tests.
const accountSlug = "issuedog"

// accountMove is an App comment with text, then a transition marker with
// fields, then, for a title, a pr-text marker holding it.
func accountMove(t *testing.T, id int64, text string, fields map[string]string, title *implementerTitle) github.Comment {
	t.Helper()
	m, err := github.FormatMarker(github.Marker{Kind: "transition", Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	body := text + "\n\n" + m
	if title != nil {
		pt, err := prTextMarker(*title, implementerSummary{WhatChanged: "x", Why: "y"})
		if err != nil {
			t.Fatal(err)
		}
		data, err := github.FormatMarker(pt)
		if err != nil {
			t.Fatal(err)
		}
		body += "\n" + data
	}
	return github.Comment{ID: id, Author: github.Author{Login: accountSlug + "[bot]", Type: "Bot"}, Body: body}
}

// accountTask is task 9 at in-progress after a round before its pick
// (comments 10 and 11, attempt 1 of the round before), then this round's
// pick (comment 50), its attempt 1, in and back on findings (60, 70), and
// its attempt 3, in (80), with findings as attempt 1's findings comment.
func accountTask(t *testing.T, findings string) (*github.Snapshot, state.Issue) {
	t.Helper()
	old := &implementerTitle{Type: "fix", Sentence: "the old round's title"}
	first := &implementerTitle{Type: "feat", Sentence: "add the `account` for @alice"}
	third := &implementerTitle{Type: "fix", Sentence: "the third try"}
	s := &github.Snapshot{Number: 9, Type: "task", Comments: []github.Comment{
		accountMove(t, 10, "old in", map[string]string{"from": "in-progress", "to": "verifying", "run": "o1", "attempt": "1"}, old),
		accountMove(t, 11, "the old round's findings", map[string]string{"from": "verifying", "to": "in-progress", "event": "v11", "attempt": "1"}, nil),
		accountMove(t, 50, "picked", map[string]string{"from": "ready", "to": "in-progress", "event": "50"}, nil),
		accountMove(t, 60, "committed", map[string]string{"from": "in-progress", "to": "verifying", "run": "r1", "attempt": "1"}, first),
		accountMove(t, 70, findings, map[string]string{"from": "verifying", "to": "in-progress", "event": "v70", "attempt": "1"}, nil),
		accountMove(t, 80, "committed", map[string]string{"from": "in-progress", "to": "verifying", "run": "r3", "attempt": "3"}, third),
	}}
	return s, state.Derive(s, accountSlug, func(int64) bool { return false })
}

// A round with a verified attempt, a failed run and findings not yet
// posted on its last attempt lists the three in order: each title, the
// findings cut to findingChars, and the run's cause, fenced. The round
// before its start is left out.
func TestRoundAccount(t *testing.T) {
	t.Parallel()
	findings := "Verify found rule 3 broken. <!-- issuedog:verify x=1 -->" + strings.Repeat("y", findingChars+50)
	s, is := accountTask(t, findings)
	bound := taskRoundBound(is)
	if bound != 50 {
		t.Fatalf("the round's bound = %d, want 50, the pick's", bound)
	}
	got := roundAccount(s, is, bound, map[int]string{2: "rule x: @bob said <!-- issuedog:transition to=done -->"}, "Verify found rule 5 broken.\n\n<!-- issuedog:verify y=2 -->")
	cut := firstChars("Verify found rule 3 broken. "+strings.Repeat("y", findingChars+50), findingChars)
	want := "- Attempt 1: the implementer committed a head titled feat: add the `account` for @\u200balice, and verify found:\n\n" +
		"  ```text\n  " + cut + "\n  ```\n\n" +
		"- Attempt 2: the run failed before it committed:\n\n" +
		"  ```text\n  rule x: @bob said &lt;!-- issuedog:transition to=done -->\n  ```\n\n" +
		"- Attempt 3: the implementer committed a head titled fix: the third try, and verify found:\n\n" +
		"  ```text\n  Verify found rule 5 broken.\n  ```"
	if got != want {
		t.Errorf("roundAccount =\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(got, "old round") {
		t.Errorf("roundAccount = %s, with the round before its start", got)
	}
	if !strings.HasPrefix(renderRoundAccount(2, got), "**Round 2, 3 attempts:**\n\n- Attempt 1:") {
		t.Errorf("renderRoundAccount = %s, want it under a line naming round 2 and its 3 attempts", renderRoundAccount(2, got))
	}
}

// A failed run whose cause isn't public, or isn't kept, points to the
// daemon's log, and an attempt that reached verifying with no findings
// yet says so.
func TestRoundAccountLogged(t *testing.T) {
	t.Parallel()
	s, is := accountTask(t, "findings")
	got := roundAccount(s, is, 50, map[int]string{2: publicCauseLogged, 4: publicCauseLogged}, "")
	want := []string{
		"- Attempt 2: the run failed before it committed; see the daemon's log for why.",
		"- Attempt 3: the implementer committed a head titled fix: the third try, and its findings aren't on the issue.",
		"- Attempt 4: the run failed before it committed; see the daemon's log for why.",
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("roundAccount =\n%s\nwant it to hold\n%s", got, w)
		}
	}
	if strings.Contains(got, "(in the daemon's log)") {
		t.Errorf("roundAccount = %s, quoting the logged cause's placeholder", got)
	}
	none := &github.Snapshot{Number: 9, Type: "task"}
	if one := renderRoundAccount(1, roundAccount(none, state.Issue{}, 0, map[int]string{1: "rule x: y"}, "")); !strings.HasPrefix(one, "**Round 1, 1 attempt:**\n\n- Attempt 1: ") {
		t.Errorf("one attempt's account = %s", one)
	}
}

// With loop.max_attempts attempts, each with findings over findingChars
// characters, as the App posts them, escaped, a title of the most
// characters, and a cause of maxLastFailure that escaping lengthens most,
// the account fits a comment, with room to spare.
func TestRoundAccountFits(t *testing.T) {
	t.Parallel()
	const attempts = 10
	findings := github.Escape(strings.Repeat("<!-- ``` @x\n", findingChars))
	title := &implementerTitle{Type: "feat", Sentence: strings.Repeat("`@x ", implementerMaxTitle/4)}
	s := &github.Snapshot{Number: 9, Type: "task"}
	failures := map[int]string{}
	for k := 1; k <= attempts; k++ {
		if k%2 == 0 {
			failures[k] = strings.Repeat("<!--", maxLastFailure/4)
			continue
		}
		id, a := int64(k*10), strconv.Itoa(k)
		s.Comments = append(s.Comments,
			accountMove(t, id, "in", map[string]string{"from": "in-progress", "to": "verifying", "run": "r" + a, "attempt": a}, title),
			accountMove(t, id+1, findings, map[string]string{"from": "verifying", "to": "in-progress", "event": "v" + a, "attempt": a}, nil))
	}
	is := state.Derive(s, accountSlug, func(int64) bool { return false })
	got := renderRoundAccount(1, roundAccount(s, is, 0, failures, ""))
	if n := strings.Count(got, "\n- Attempt "); n != attempts || strings.Count(got, "verify found") != attempts/2 {
		t.Fatalf("the account lists %d attempts, want %d, each with what failed:\n%s", n, attempts, got)
	}
	if n := textLen(got); n > maxText-textRoom {
		t.Errorf("the account of %d attempts is %d characters, over %d", attempts, n, maxText-textRoom)
	}
}

// The verifier's re-plan notice and its hand-off's history give the
// round's account with why each failed run failed as its result carries
// them (Result.Failures), kept past the implementer's move to verifying,
// in place of pointing to the daemon's log.
func TestVerifierFactsQuoteKeptFailures(t *testing.T) {
	t.Parallel()
	s, is := accountTask(t, "findings")
	v := &Verifier{Daemon: &Daemon{Config: config.Defaults()}}
	f := v.facts(Result{S: s, Failures: map[int]string{2: "rule x: one"}}, is, accountSlug)
	want := "- Attempt 2: the run failed before it committed:\n\n  ```text\n  rule x: one\n  ```\n\n- Attempt 3: "
	for name, got := range map[string]string{"the re-plan notice": f.Replan(3, "last"), "the hand-off's history": f.History("last")} {
		if !strings.Contains(got, want) || strings.Contains(got, "daemon's log") {
			t.Errorf("%s =\n%s\nwant it to hold\n%s\nand no pointer to the daemon's log", name, got, want)
		}
	}
}
