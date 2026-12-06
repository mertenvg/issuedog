package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file applies a settings request's draft on its approval (SPEC §7.4,
// §13): the changes merged over the installation overrides in force and
// checked against main's config, then the Decisions lines, the close with
// the record of the whole set, and the swap to that set.

// settingsHook is how step 1 reaches the daemon's installation overrides:
// overrides, the set in force; parse, which parses main's config as it last
// loaded well with a set applied, and swaps nothing; and set, which makes a
// set the one in force (Daemon.SetOverrides).
type settingsHook struct {
	overrides func() []config.Override
	parse     func([]config.Override) error
	set       func([]config.Override) error
}

// errNoMainConfig is parse's error before main's config has loaded well:
// the draft isn't to blame, so the approval waits for the next pass.
var errNoMainConfig = errors.New("no config has loaded from main yet")

// settingsHook is d's hook, for NewStep.
func (d *Daemon) settingsHook() *settingsHook {
	return &settingsHook{
		overrides: d.Overrides,
		parse: func(set []config.Override) error {
			if d.configData == nil {
				return errNoMainConfig
			}
			_, err := config.ParseWith(d.configData, set)
			return err
		},
		set: d.SetOverrides,
	}
}

// settingsNotWired is why a step 1 with no settingsHook, as in tests that
// don't need one, approves no settings draft.
const settingsNotWired = "this daemon has no installation settings to apply a settings draft to, so I can't approve it"

// settingsReplay reports whether s's body is the App's rewrite on the
// approval key, so the approval was applied to it already, and only the
// close may be left (applySettings): its last edit is the App's, and its
// rewrite marker names key.
func settingsReplay(s *github.Snapshot, appSlug string, key state.Key) bool {
	m, _, ok := state.ParseRewrite(s.Body)
	return ok && state.IsApp(s.BodyEdit.By, appSlug) && m.Fields[key.Field] == key.ID
}

// settingsDraftOf returns the changes of the last settings draft marker in
// body (state.SettingsDraftOf), or false if it has none that reads.
func settingsDraftOf(body string) ([]config.Change, bool) {
	var changes []config.Change
	found := false
	for _, m := range github.ParseMarkers(body) {
		if c, ok := state.SettingsDraftOf(m); ok {
			changes, found = c, true
		}
	}
	return changes, found
}

// applySettings applies the draft of s, a settings request at spec-review
// whose latest revision, latest, login approved at at, on key, the
// approval's (SPEC §7.4). by says whose approval it is, as approve's does,
// and seen is the move's seen. With no hook, or no draft in the body, it
// only logs.
//  1. The draft's changes are merged over the overrides in force
//     (config.Merge), each changed entry recording s, login and at, and
//     main's config is parsed with the result.
//  2. If that fails, the issue goes back to clarifying on settings-invalid,
//     with the reason, and nothing is applied: the next draft fixes it.
//  3. Else one Decisions line per change goes into the body
//     (settingsDecisionLines), the App's rewrite with its marker keyed by
//     key, unless the marker names key already, after a crash. Then the
//     set is put in force, so the next pass runs on it, and last the
//     issue closes as completed on settings-applied, with the revision's
//     rev and hash, a list of the changes, and the record of the whole set
//     (state.SettingsRecordMarker). The set goes first since step 1 never
//     comes back to a move to closed that a failed close left: a replay
//     merges the same set over it again, and a restart restores the set
//     from the record (settingsRestore).
func (a *Applier) applySettings(ctx context.Context, s *github.Snapshot, d Dirt, latest state.Revision, key state.Key,
	by, login string, at time.Time, seen string) error {
	hook := a.settings
	if hook == nil {
		logr.Debugf("%s/%s#%d: not approving settings draft revision %d by %s: %s", a.Owner, a.Repo, s.Number, latest.Rev, by, settingsNotWired)
		return nil
	}
	changes, ok := settingsDraftOf(s.Body)
	if !ok {
		logr.Warnf("%s/%s#%d: not approving settings draft revision %d by %s: the body has no settings draft that reads", a.Owner, a.Repo, s.Number, latest.Rev, by)
		return nil
	}
	at = at.UTC().Truncate(time.Second)
	set := config.Merge(hook.overrides(), changes)
	for i, o := range set {
		if slices.ContainsFunc(changes, func(c config.Change) bool { return c.Key == o.Key && !c.Reset }) {
			set[i].Issue, set[i].By, set[i].At = s.Number, login, at
		}
	}
	fields := ivSettingsFields(map[string]string{"rev": strconv.Itoa(latest.Rev), "body": latest.Hash, state.FieldSeen: seen})
	if err := hook.parse(set); errors.Is(err, errNoMainConfig) {
		return fmt.Errorf("apply the settings draft: %w", err)
	} else if err != nil {
		logr.Infof("%s/%s#%d: sending settings draft revision %d back: main's config with it applied fails: %v", a.Owner, a.Repo, s.Number, latest.Rev, err)
		m := Move{To: state.Clarifying, Trigger: state.TriggerSettingsInvalid, Key: key, Fields: fields,
			Text: fmt.Sprintf("Revision %d of the settings draft is approved, by %s, but I didn't apply it, "+
				"because `main`'s config with these settings applied fails: %s.\n\n"+
				"Nothing is applied. I'll draft the settings again, and the next draft should fix this.", latest.Rev, by, inline(err.Error()))}
		if err := a.Transition(ctx, s, d.Has, m); err != nil {
			return fmt.Errorf("send the settings draft back: %w", err)
		}
		return nil
	}
	record, err := state.SettingsRecordMarker(set)
	if err != nil {
		return fmt.Errorf("apply the settings draft: %w", err)
	}
	if !settingsReplay(s, a.AppSlug, key) {
		_, rest, ok := state.ParseRewrite(s.Body)
		if !ok {
			rest = s.Body
		}
		body, _ := recordedBody(rest, settingsDecisionLines(changes, login, at))
		if _, err := rewriteBody(ctx, a, s, d, key, body, "settings decisions", true); err != nil {
			return err
		}
	}
	m := Move{To: state.Closed, Trigger: state.TriggerSettingsApplied, Key: key, Fields: fields, StateReason: "completed",
		Markers: []github.Marker{record},
		Text: fmt.Sprintf("Revision %d of the settings draft is approved, by %s, and applied:\n\n%s\n\n"+
			"These installation settings are in force from the next pass, with no change to any file on `main`.",
			latest.Rev, by, strings.Join(settingsApplied(changes), "\n"))}
	if err := hook.set(set); err != nil {
		return fmt.Errorf("put the applied settings in force: %w", err)
	}
	if err := a.Transition(ctx, s, d.Has, m); err != nil {
		return fmt.Errorf("close the settings request: %w", err)
	}
	logr.Infof("%s/%s#%d: applied the settings draft: %s", a.Owner, a.Repo, s.Number, overridesLine(set))
	return nil
}

// settingsDecisionLines are the Decisions lines of changes, approved by
// login at at (SPEC §7.4), one per change, for RecordDecisions'
// recordedBody: "Applied <key>=<value>, approved by <login> at <time>", or
// "Returned <key> to main's value, ..." for a reset, the time in RFC 3339.
// The key and value are code spans (settingsCode), and the login defused.
func settingsDecisionLines(changes []config.Change, login string, at time.Time) []string {
	lines := make([]string, len(changes))
	for i, c := range changes {
		lines[i] = github.Escape(fmt.Sprintf("%s%s at %s", settingsDecisionWhat(c), defuse(login), at.UTC().Format(time.RFC3339)))
	}
	return lines
}

// settingsDecisionWhat is how c's Decisions line starts, up to the
// approver's login (settingsDecisionLines): "Applied <key>=<value>,
// approved by ", or "Returned <key> to main's value, approved by ".
func settingsDecisionWhat(c config.Change) string {
	if c.Reset {
		return "Returned " + settingsCode(c.Key) + " to main's value, approved by "
	}
	return "Applied " + settingsCode(c.Key) + "=" + settingsCode(c.Value) + ", approved by "
}

// settingsWithdraw takes the Decisions lines out of the body of s, a
// settings request, when an approval wrote them before a crash and won't
// finish (SPEC §7.4): s is open at clarifying or spec-review, its body is
// clean and the App's rewrite on an approval's key, and that rewrite has
// lines for its draft's changes (settingsWithdrawnBody). Step 1 runs it
// after the comments and the reactions, so by then a live approval has
// replayed and closed the issue: what's left is one the owner withdrew,
// by removing the 👍 or sending the spec back, or one a replay sent back
// on settings-invalid. Nothing of it is in force, so its lines go, and
// the interviewer, or ReviewVisit's next revision, gets the draft without
// them. A hold waits: its /resume may replay the approval.
func (a *Applier) settingsWithdraw(ctx context.Context, s *github.Snapshot, d Dirt) error {
	is := state.Derive(s, a.AppSlug, d.Has)
	if s.Closed || !is.Item.Settings || is.Stage != state.Clarifying && is.Stage != state.SpecReview ||
		d.Has(state.BodyID) || !state.IsApp(s.BodyEdit.By, a.AppSlug) {
		return nil
	}
	body, ok := settingsWithdrawnBody(s.Body)
	if !ok {
		return nil
	}
	logr.Infof("%s/%s#%d: taking the Decisions lines of a settings approval that didn't finish out of the body", a.Owner, a.Repo, s.Number)
	updated, _, err := a.Client.Issues.Update(ctx, a.Owner, a.Repo, s.Number, gogithub.UpdateIssueRequest{Body: &body})
	if err != nil {
		return fmt.Errorf("take the settings decisions out of the body: %w", err)
	}
	s.Body, s.BodyEdit = updated.GetBody(), github.Edit{By: github.Author{Login: a.AppSlug + "[bot]", Type: "Bot"}, At: updated.GetUpdatedAt().Time}
	return nil
}

// settingsWithdrawnBody is body, the App's rewrite on an approval's key
// (applySettings), without the Decisions lines of its settings draft's
// changes (settingsDecisionWhat), whoever approved them and when, under
// the same marker: the section keeps its other lines, renumbered, and with
// none left says "None yet.", as the draft did (sectionBody). It's false
// when body is no such rewrite, or has no such line.
func settingsWithdrawnBody(body string) (string, bool) {
	m, rest, ok := state.ParseRewrite(body)
	if !ok || m.Fields["cmd"] == "" {
		return "", false
	}
	changes, ok := settingsDraftOf(rest)
	if !ok {
		return "", false
	}
	_, have, _, _ := decisionsSection(rest)
	var kept []string
	for _, l := range have {
		t := decisionText(l)
		if !slices.ContainsFunc(changes, func(c config.Change) bool { return strings.HasPrefix(t, github.Escape(settingsDecisionWhat(c))) }) {
			kept = append(kept, t)
		}
	}
	if len(kept) == len(have) {
		return "", false
	}
	f, err := github.FormatMarker(m)
	if err != nil {
		return "", false
	}
	return f + "\n" + sectionBody(rest, kept), true
}

// settingsApplied lists changes as the close's text does: a bullet per
// change, its key and its value, or that it's back to main's value.
func settingsApplied(changes []config.Change) []string {
	lines := make([]string, len(changes))
	for i, c := range changes {
		lines[i] = "- " + settingsCode(c.Key) + ": " + settingsCode(c.Value)
		if c.Reset {
			lines[i] = "- " + settingsCode(c.Key) + ": back to main's value"
		}
	}
	return lines
}
