package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
)

// This file writes the bodies of the issues self-evidence files (SPEC
// §16), without their origin markers (daemonChild adds them), escaped
// (SPEC §5.1): a summary, from what GitHub or Claude Code gave, is made
// safe as agent text is, and a sentence of main's SPEC.md is fenced.

// evidenceSpecTitle is the spec task's title.
const evidenceSpecTitle = "Write the recorded observations into SPEC.md's section 16 as checked live"

// evidenceSentence is key's observation sentence in spec, main's SPEC.md:
// from "Observation `<key>`" to the next observation on its line, or the
// line's end, or "" for none.
func evidenceSentence(spec string, key evidence.Key) string {
	obs := "Observation `" + string(key) + "`"
	_, rest, ok := strings.Cut(spec, obs)
	if !ok {
		return ""
	}
	rest, _, _ = strings.Cut(rest, "\n")
	rest, _, _ = strings.Cut(rest, " Observation `")
	return obs + rest
}

// evidenceChecked is the sentence that replaces r's observation sentence
// in SPEC.md (SPEC §16): "Observation `<key>`: checked live (YYYY-MM-DD,
// confirmed|refuted): <summary>.", with no summary part for none.
func evidenceChecked(r evidence.Record) string {
	s := fmt.Sprintf("Observation `%s`: checked live (%s, %s)", r.Key, r.At.UTC().Format(time.DateOnly), r.Result)
	if sum := strings.TrimSuffix(r.Summary, "."); sum != "" {
		s += ": " + sum
	}
	return s + "."
}

// renderEvidenceBug is the body of the bug for r, a refutation of item,
// which the daemon relies on (SPEC §16): an SPEC §11.2 task whose Context
// names the key, the item, the summary, the date and relied, what main's
// SPEC.md says the daemon relies on, and whose Change is to reconcile the
// daemon, the fakes and the spec with what was observed.
func renderEvidenceBug(item evidence.Item, r evidence.Record, relied string) string {
	observed, spec := "It recorded no summary of what it saw.", "Main's SPEC.md has no sentence for it in section 16."
	if s := inline(r.Summary); s != "" {
		observed = "What it saw: " + s
	}
	if relied != "" {
		spec = "What the daemon relies on, as main's SPEC.md says it:\n\n" + ivFenced(relied)
	}
	return github.Escape(strings.Join([]string{
		humanHeader("none", "", "p1"),
		fmt.Sprintf("## Context\n\nOn %s, the daemon observed `%s`, of SPEC.md's section 16 item **%s**, refuted: a behaviour it relies on didn't hold. %s\n\n%s",
			r.At.UTC().Format(time.DateOnly), r.Key, item.Section, observed, spec),
		"## Change\n\nReconcile the daemon, the fakes in `internal/github/githubtest` and SPEC.md with the observed behaviour: " +
			"make the daemon handle it, make the fakes behave as observed, and make the spec's item say what holds.",
		"## Acceptance criteria\n\n" + bullets([]string{
			fmt.Sprintf("The daemon handles the behaviour observed for `%s`, and relies on nothing it refuted.", r.Key),
			"The fakes in `internal/github/githubtest` behave as observed.",
			fmt.Sprintf("SPEC.md's item **%s** describes the behaviour as observed.", item.Section),
		}),
		"## Definition of done\n\n" + bullets(failureDone),
		"## Test plan\n\nA test whose fakes behave as observed, which fails before the change and passes after it.",
	}, "\n\n"))
}

// renderEvidenceSpec is the spec task's body for records, those main's
// SPEC.md doesn't show as checked live (SPEC §16): an SPEC §11.2 task
// whose Change gives the rule that each sentence replaces its item's
// observation sentence, then each record's sentence (evidenceChecked).
func renderEvidenceSpec(records []evidence.Record) string {
	parts := []string{
		humanHeader("none", "docs", "p2"),
		"## Context\n\nThe daemon's evidence comments on the digest record the section 16 observations below, but main's SPEC.md doesn't show them as checked live.",
		"## Change\n\nIn SPEC.md's section 16, replace each key's observation sentence, the one that starts \"Observation `<key>`\" and ends where its line or the next observation does, " +
			"with the sentence given for it below, exactly as given. Change nothing else.",
	}
	for _, r := range records {
		item, _ := evidence.Lookup(r.Key)
		parts = append(parts, fmt.Sprintf("### `%s`, in **%s**\n\n%s", r.Key, item.Section, ivFenced(evidenceChecked(r))))
	}
	return github.Escape(strings.Join(append(parts,
		"## Acceptance criteria\n\n"+bullets([]string{"Each key above has its sentence in SPEC.md's section 16, in place of its observation sentence.", "Nothing else in SPEC.md changes."}),
		"## Definition of done\n\n"+bullets([]string{"SPEC.md shows each key above as checked live", "No new skip markers"}),
		"## Test plan\n\nRun `go test ./internal/evidence`: the catalogue still matches SPEC.md's keys.",
	), "\n\n"))
}
