package state

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
)

var settingsSet = []config.Override{
	{Key: "stages.model.planner", Value: "opus", Issue: 12, By: "owner", At: time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC)},
	{Key: "verify.forbid", Value: `["a b", "@c <x>, 100%"]`, Issue: 14, By: "o-2", At: time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC)},
}

// formatParse writes m as FormatMarker does and reads it back as Derive
// would, from the App's comment.
func formatParse(t *testing.T, m github.Marker) github.Marker {
	t.Helper()
	s, err := github.FormatMarker(m)
	if err != nil {
		t.Fatalf("FormatMarker(%+v): %v", m, err)
	}
	got := github.ParseMarkers("Applied.\n\n" + s)
	if len(got) != 1 {
		t.Fatalf("ParseMarkers(%q) = %+v, want one marker", s, got)
	}
	return got[0]
}

// The record holds the full set, each override's key, value, issue,
// approver and time, and reads back to exactly what was formatted, the
// empty set included; a time in another zone reads back in UTC.
func TestSettingsRecordRoundTrip(t *testing.T) {
	t.Parallel()
	for _, set := range [][]config.Override{settingsSet, settingsSet[:1], {}, nil} {
		m, err := SettingsRecordMarker(set)
		if err != nil {
			t.Fatalf("SettingsRecordMarker(%+v): %v", set, err)
		}
		if m.Kind != SettingsKind || m.Fields["set"] == "" || len(m.Fields) != 1 {
			t.Errorf("SettingsRecordMarker(%+v) = %+v, want kind settings with set alone", set, m)
		}
		got, ok := SettingsRecordOf(formatParse(t, m))
		want := set
		if want == nil {
			want = []config.Override{}
		}
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("SettingsRecordOf = %+v, %v; want %+v, true", got, ok, want)
		}
	}
	zone := time.FixedZone("x", 3600)
	local := []config.Override{{Key: "loop.max_attempts", Value: "3", Issue: 1, By: "owner", At: time.Date(2026, 1, 1, 1, 0, 0, 0, zone)}}
	m, err := SettingsRecordMarker(local)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := SettingsRecordOf(formatParse(t, m))
	if !ok || len(got) != 1 || got[0].At != time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) {
		t.Errorf("SettingsRecordOf = %+v, %v; want the time in UTC", got, ok)
	}
	if local[0].At.Location() != zone {
		t.Error("SettingsRecordMarker changed its argument")
	}
}

// The draft holds each change, a value or a reset, and reads back to
// exactly what was formatted.
func TestSettingsDraftRoundTrip(t *testing.T) {
	t.Parallel()
	for _, changes := range [][]config.Change{
		{{Key: "stages.model.planner", Value: "opus"}, {Key: "loop.max_attempts", Reset: true}, {Key: "verify.forbid", Value: `["a b", "<c>,%"]`}},
		{},
	} {
		m, err := SettingsDraftMarker(changes)
		if err != nil {
			t.Fatalf("SettingsDraftMarker(%+v): %v", changes, err)
		}
		if m.Kind != SettingsKind || m.Fields["draft"] == "" || len(m.Fields) != 1 {
			t.Errorf("SettingsDraftMarker(%+v) = %+v, want kind settings with draft alone", changes, m)
		}
		if got, ok := SettingsDraftOf(formatParse(t, m)); !ok || !reflect.DeepEqual(got, changes) {
			t.Errorf("SettingsDraftOf = %+v, %v; want %+v, true", got, ok, changes)
		}
	}
}

// A record or draft that doesn't read back whole is rejected, and so is
// one that SettingsRecordOf or SettingsDraftOf wouldn't read back when
// it's written.
func TestSettingsDamaged(t *testing.T) {
	t.Parallel()
	rec := func(json string) github.Marker {
		return github.Marker{Kind: SettingsKind, Fields: map[string]string{"set": github.EncodeValue(json)}}
	}
	good, err := SettingsRecordMarker(settingsSet)
	if err != nil {
		t.Fatal(err)
	}
	const at = `"at":"2026-01-01T00:00:00Z"`
	for name, m := range map[string]github.Marker{
		"another kind":          {Kind: "created", Fields: good.Fields},
		"no set":                {Kind: SettingsKind, Fields: map[string]string{"draft": good.Fields["set"]}},
		"a bad percent":         {Kind: SettingsKind, Fields: map[string]string{"set": good.Fields["set"] + "%4"}},
		"cut short":             {Kind: SettingsKind, Fields: map[string]string{"set": good.Fields["set"][:len(good.Fields["set"])-3]}},
		"null":                  rec("null"),
		"an object":             rec(`{"key":"a","value":"b","issue":1,"by":"o",` + at + `}`),
		"trailing data":         rec(`[]x`),
		"a bad key":             rec(`[{"key":"A b","value":"b","issue":1,"by":"o",` + at + `}]`),
		"no value":              rec(`[{"key":"a","issue":1,"by":"o",` + at + `}]`),
		"no issue":              rec(`[{"key":"a","value":"b","by":"o",` + at + `}]`),
		"no approver":           rec(`[{"key":"a","value":"b","issue":1,` + at + `}]`),
		"no time":               rec(`[{"key":"a","value":"b","issue":1,"by":"o"}]`),
		"a bad time":            rec(`[{"key":"a","value":"b","issue":1,"by":"o","at":"soon"}]`),
		"an issue that's text":  rec(`[{"key":"a","value":"b","issue":"1","by":"o",` + at + `}]`),
		"a draft for a record":  {Kind: SettingsKind, Fields: map[string]string{"set": github.EncodeValue(`[{"key":"a","reset":true}]`)}},
		"an empty set field":    {Kind: SettingsKind, Fields: map[string]string{"set": ""}},
		"a record of no fields": {Kind: SettingsKind},
	} {
		if got, ok := SettingsRecordOf(m); ok || got != nil {
			t.Errorf("%s: SettingsRecordOf = %+v, %v; want nil, false", name, got, ok)
		}
	}
	draft := func(json string) github.Marker {
		return github.Marker{Kind: SettingsKind, Fields: map[string]string{"draft": github.EncodeValue(json)}}
	}
	for name, m := range map[string]github.Marker{
		"another kind":       {Kind: "origin", Fields: draft(`[]`).Fields},
		"a record's field":   {Kind: SettingsKind, Fields: map[string]string{"set": github.EncodeValue(`[]`)}},
		"a bad percent":      {Kind: SettingsKind, Fields: map[string]string{"draft": "%5B%5"}},
		"null":               draft("null"),
		"a bad key":          draft(`[{"key":"a..b","value":"x"}]`),
		"neither":            draft(`[{"key":"a"}]`),
		"both":               draft(`[{"key":"a","value":"x","reset":true}]`),
		"a reset that's not": draft(`[{"key":"a","reset":"yes"}]`),
	} {
		if got, ok := SettingsDraftOf(m); ok || got != nil {
			t.Errorf("%s: SettingsDraftOf = %+v, %v; want nil, false", name, got, ok)
		}
	}
	for name, o := range map[string]config.Override{
		"a bad key": {Key: "A", Value: "b", Issue: 1, By: "o", At: time.Unix(1, 0)},
		"no value":  {Key: "a", Issue: 1, By: "o", At: time.Unix(1, 0)},
		"no issue":  {Key: "a", Value: "b", By: "o", At: time.Unix(1, 0)},
		"no time":   {Key: "a", Value: "b", Issue: 1, By: "o"},
	} {
		if _, err := SettingsRecordMarker([]config.Override{settingsSet[0], o}); err == nil {
			t.Errorf("SettingsRecordMarker with %s: no error", name)
		}
	}
	for name, c := range map[string]config.Change{
		"a bad key": {Key: "", Value: "b"},
		"neither":   {Key: "a"},
		"both":      {Key: "a", Value: "b", Reset: true},
	} {
		if _, err := SettingsDraftMarker([]config.Change{c}); err == nil {
			t.Errorf("SettingsDraftMarker with %s: no error", name)
		}
	}
}

// LatestSettingsRecord takes the newest record that counts: not a dirty
// one, someone else's, or a damaged one, and none without a record.
func TestLatestSettingsRecord(t *testing.T) {
	t.Parallel()
	format := func(set []config.Override) string {
		m, err := SettingsRecordMarker(set)
		if err != nil {
			t.Fatal(err)
		}
		s, err := github.FormatMarker(m)
		if err != nil {
			t.Fatal(err)
		}
		return "Applied.\n\n" + s
	}
	older, newer, empty := format(settingsSet[:1]), format(settingsSet), format(nil)
	damaged := strings.Replace(newer, "set=", "set=%ZZ", 1)
	two := []github.Author{appBot, appBot}
	for _, tt := range []struct {
		name   string
		s      *github.Snapshot
		dirty  func(int64) bool
		want   []config.Override
		wantOK bool
	}{
		{"the newest of two", snap("", two, older, newer), clean, settingsSet, true},
		{"the newest, the empty set", snap("", two, newer, empty), clean, []config.Override{}, true},
		{"an older one before a dirty one", snap("", two, older, newer), dirtyIDs(2), settingsSet[:1], true},
		{"an older one before a damaged one", snap("", two, older, damaged), clean, settingsSet[:1], true},
		{"the App's before someone else's", snap("", []github.Author{appBot, owner}, older, newer), clean, settingsSet[:1], true},
		{"a draft is no record", snap("", []github.Author{appBot}, "<!-- issuedog:settings draft=%5B%5D -->"), clean, nil, false},
		{"none", snap("", []github.Author{appBot}, "Hello."), clean, nil, false},
	} {
		got, ok := LatestSettingsRecord(Derive(tt.s, slug, tt.dirty))
		if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: LatestSettingsRecord = %+v, %v; want %+v, %v", tt.name, got, ok, tt.want, tt.wantOK)
		}
	}
}
