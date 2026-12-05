package daemon

import (
	"fmt"
	"strings"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// renderSettingsDraft renders a settings outcome's entries as a settings
// request's body, its draft (SPEC §11.7): a Settings section with one bullet
// per entry, in order, its key and its new value, or for a reset, that it
// goes back to main's value, naming that value, mainValues' for the key,
// when there is one; then a Decisions section with none yet, escaped; then
// last the draft's marker (state.SettingsDraftMarker), which holds the
// changes as the daemon applies them. An entry the marker refuses, such as
// one with both a value and a reset, is an error, as checkSettings fails
// it.
func renderSettingsDraft(entries []interviewSetting, mainValues map[string]string) (string, error) {
	changes := make([]config.Change, len(entries))
	lines := make([]string, len(entries))
	for i, e := range entries {
		changes[i] = config.Change{Key: e.Key, Value: e.Value, Reset: e.Reset}
		key := settingsCode(e.Key)
		switch now := mainValues[e.Key]; {
		case !e.Reset:
			lines[i] = "- " + key + ": " + settingsCode(e.Value)
		case strings.TrimSpace(now) != "":
			lines[i] = "- " + key + ": back to main's value (now " + settingsCode(now) + ")"
		default:
			lines[i] = "- " + key + ": back to main's value"
		}
	}
	m, err := state.SettingsDraftMarker(changes)
	if err != nil {
		return "", fmt.Errorf("render the settings draft: %w", err)
	}
	marker, err := github.FormatMarker(m)
	if err != nil {
		return "", fmt.Errorf("render the settings draft: %w", err)
	}
	body := github.Escape(strings.Join([]string{
		"## Settings\n\n" + orNone(strings.Join(lines, "\n")),
		"## Decisions\n\nNone yet.",
	}, "\n\n"))
	return body + "\n\n" + marker, nil
}

// settingsCode is s, a key or a value of a settings draft, as an inline
// code span that shows it as typed, on one line: normalized, defused, and
// fenced by one more backtick than its longest run of them, with a space
// inside each end when it starts or ends with a backtick or a space, which
// CommonMark strips. Inside it, no Markdown or HTML of s renders.
func settingsCode(s string) string {
	s = defuse(normalize(strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s), ""))
	run, longest := 0, 0
	for _, c := range []byte(s) {
		if c != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		s = " " + s + " "
	}
	fence := strings.Repeat("`", longest+1)
	return fence + s + fence
}

// renderSettingsNote renders the text of a settings draft's revision
// comment, before the revision: out's message, if any, escaped. The cc line
// goes after the revision, as a spec's does (renderSpecNote).
func renderSettingsNote(out interviewOutput) string {
	if strings.TrimSpace(out.Message) == "" {
		return ""
	}
	return github.Escape(block(out.Message))
}
