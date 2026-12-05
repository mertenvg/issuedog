package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
)

// SettingsKind is the kind of a settings request (SPEC §4): the kind field
// of its transition markers, which gives it ClassSettings (Item.Settings),
// and the kind of its record and draft markers (SPEC §5).
const SettingsKind = "settings"

// SettingsRecordMarker returns the record of the installation overrides
// that stand once a settings request is applied (SPEC §5, section 13):
// kind settings, with set=<the JSON of set>, percent-encoded
// (github.EncodeValue), each override with its key, value, issue,
// approver and time, the time in UTC. A nil set is the empty set. An
// override SettingsRecordOf wouldn't read back is an error.
func SettingsRecordMarker(set []config.Override) (github.Marker, error) {
	out := make([]config.Override, len(set))
	for i, o := range set {
		if err := validOverride(o); err != nil {
			return github.Marker{}, fmt.Errorf("settings record: %w", err)
		}
		o.At = o.At.UTC()
		out[i] = o
	}
	return settingsMarker("set", out)
}

// SettingsDraftMarker returns the marker of a settings request's draft
// (SPEC §5): kind settings, with draft=<the JSON of changes>,
// percent-encoded, each change with its key and value, or reset. A change
// SettingsDraftOf wouldn't read back is an error.
func SettingsDraftMarker(changes []config.Change) (github.Marker, error) {
	for _, c := range changes {
		if err := validChange(c); err != nil {
			return github.Marker{}, fmt.Errorf("settings draft: %w", err)
		}
	}
	if changes == nil {
		changes = []config.Change{}
	}
	return settingsMarker("draft", changes)
}

func settingsMarker(field string, v any) (github.Marker, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return github.Marker{}, fmt.Errorf("settings %s: %w", field, err)
	}
	return github.Marker{Kind: SettingsKind, Fields: map[string]string{field: github.EncodeValue(string(b))}}, nil
}

// SettingsRecordOf returns the overrides that m, a settings record,
// holds, in its order, and true: a non-nil slice, empty for the empty set.
// It's false for any other marker, and for a damaged one: a set that
// doesn't decode, isn't a JSON list of overrides, or has an override
// without a valid key, a value, its issue, its approver or its time.
func SettingsRecordOf(m github.Marker) ([]config.Override, bool) {
	var set []config.Override
	if !settingsField(m, "set", &set) {
		return nil, false
	}
	for _, o := range set {
		if validOverride(o) != nil {
			return nil, false
		}
	}
	return set, true
}

// SettingsDraftOf returns the changes that m, a settings draft, holds, in
// its order, and true: a non-nil slice. It's false for any other marker,
// and for a damaged one: a draft that doesn't decode, isn't a JSON list of
// changes, or has a change without a valid key, or with both or neither of
// a value and reset.
func SettingsDraftOf(m github.Marker) ([]config.Change, bool) {
	var changes []config.Change
	if !settingsField(m, "draft", &changes) {
		return nil, false
	}
	for _, c := range changes {
		if validChange(c) != nil {
			return nil, false
		}
	}
	return changes, true
}

// settingsField decodes field of the settings marker m into the slice
// that list points to, and reports whether it holds a JSON list, as
// settingsMarker writes it: never null.
func settingsField(m github.Marker, field string, list any) bool {
	raw, ok := m.Fields[field]
	if m.Kind != SettingsKind || !ok {
		return false
	}
	s, err := github.DecodeValue(raw)
	return err == nil && strings.HasPrefix(s, "[") && json.Unmarshal([]byte(s), list) == nil
}

func validOverride(o config.Override) error {
	if err := config.ValidKey(o.Key); err != nil {
		return err
	}
	if o.Value == "" || o.Issue <= 0 || o.By == "" || o.At.IsZero() {
		return fmt.Errorf("override %s: no value, issue, approver or time", o.Key)
	}
	return nil
}

func validChange(c config.Change) error {
	if err := config.ValidKey(c.Key); err != nil {
		return err
	}
	if c.Reset == (c.Value != "") {
		return errors.New("change " + c.Key + ": not one of a value and reset")
	}
	return nil
}

// LatestSettingsRecord returns the overrides that the newest settings
// record among is's markers that count holds (SettingsRecordOf), and
// true, or false if there's none. A record in a dirty comment doesn't
// count, since Derive skips it, nor does a damaged one.
func LatestSettingsRecord(is Issue) ([]config.Override, bool) {
	var found []config.Override
	for _, m := range is.Markers {
		if set, ok := SettingsRecordOf(m); ok {
			found = set
		}
	}
	return found, found != nil
}
