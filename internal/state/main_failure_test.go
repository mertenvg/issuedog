package state

import (
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// MainFailureOf reads the origin of the bug the App filed for a failure of
// main, main=<SHA> alone (SPEC §7.5): a full SHA, SHA-1 or SHA-256, with
// other fields ignored. It rejects a short or malformed SHA, a conflict
// bug's story= tip= main=, a story branch failure's, a plan's and a
// follow-up's.
func TestMainFailureOf(t *testing.T) {
	t.Parallel()
	marker := func(kind string, kv ...string) github.Marker {
		m := github.Marker{Kind: kind, Fields: map[string]string{}}
		for i := 0; i+1 < len(kv); i += 2 {
			m.Fields[kv[i]] = kv[i+1]
		}
		return m
	}
	sha256 := failureMain + "0123456789abcdef0123456789abcdef01234567"[:24]
	for name, tt := range map[string]struct {
		m   github.Marker
		tip string
	}{
		"main alone":   {marker("origin", "main", failureMain), failureMain},
		"a SHA-256":    {marker("origin", "main", sha256), sha256},
		"other fields": {marker("origin", "main", failureMain, "x", "y"), failureMain},
	} {
		if tip, ok := MainFailureOf(tt.m); !ok || tip != tt.tip {
			t.Errorf("%s: MainFailureOf = %q, %t; want %q", name, tip, ok, tt.tip)
		}
	}
	for name, m := range map[string]github.Marker{
		"a short SHA":            marker("origin", "main", failureMain[:7]),
		"a SHA one short":        marker("origin", "main", failureMain[:39]),
		"a SHA in capitals":      marker("origin", "main", strings.ToUpper(failureMain)),
		"a ref":                  marker("origin", "main", "main"),
		"an empty main":          marker("origin", "main", ""),
		"no main":                marker("origin"),
		"a conflict bug's":       marker("origin", "story", "#625", "tip", failureTip, "main", failureMain),
		"a story with main":      marker("origin", "story", "#625", "main", failureMain),
		"a tip with main":        marker("origin", "tip", failureTip, "main", failureMain),
		"a story branch failure": marker("origin", "story", "#625", "tip", failureTip),
		"a plan's":               marker("origin", "plan", "#625", "rev", "1", "item", "T1"),
		"a plan's with main":     marker("origin", "plan", "#625", "rev", "1", "item", "T1", "main", failureMain),
		"a follow-up's":          marker("origin", "verify", "#625", "run", "r", "item", "F1"),
		"another kind":           marker("revision", "main", failureMain),
	} {
		if tip, ok := MainFailureOf(m); ok || tip != "" {
			t.Errorf("%s: MainFailureOf = %q, %t; want nothing", name, tip, ok)
		}
	}
}

// Derive reads main's failure's origin where it reads a story branch
// failure's: from the App's clean body, or else the newest clean App
// comment's, into MainTip alone, and Any counts it. FromFailure follows
// it, so the bug, with no parent, is a bug the daemon filed (ClassBug)
// from intake, which takes the created row to ready with no interview. A
// marker in a person's issue, a dirty body, or one with a short SHA gives
// none, and the bug is a new bug.
func TestDeriveMainFailureOrigin(t *testing.T) {
	t.Parallel()
	bug := "<!-- issuedog:origin main=" + failureMain + " -->"
	body := Origin{MainTip: failureMain, Comment: BodyID}
	byPerson := snap("Main is broken.\n\n"+bug, nil)
	byPerson.Author = owner
	edited := snap("Main is broken, edited.", []github.Author{appBot}, "Reposted.\n\n"+bug)
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Origin
	}{
		{"the App's clean body", snap("Main is broken.\n\n"+bug, nil), clean, body},
		{"a repost after a dirty body", edited, dirtyIDs(BodyID), Origin{MainTip: failureMain, Comment: 1}},
		{"a dirty body", snap("Main is broken.\n\n"+bug, nil), dirtyIDs(BodyID), Origin{}},
		{"a person's issue", byPerson, clean, Origin{}},
		{"a short SHA", snap("<!-- issuedog:origin main="+failureMain[:12]+" -->", nil), clean, Origin{}},
	} {
		tt.s.Type = "bug"
		is := Derive(tt.s, slug, tt.dirty)
		if is.Origin != tt.want {
			t.Errorf("%s: origin = %+v, want %+v", tt.name, is.Origin, tt.want)
		}
		filed := tt.want != Origin{}
		if is.Item.FromFailure != filed || is.Item.FromPlan || is.Item.FollowUp || is.Item.Human || is.Item.HasParent {
			t.Errorf("%s: item = %+v; want FromFailure %t alone", tt.name, is.Item, filed)
		}
		if is.Origin.Any() != filed {
			t.Errorf("%s: Any = %t, want %t", tt.name, is.Origin.Any(), filed)
		}
		class, err := ClassOf(is.Item)
		want := ClassNewBug
		if filed {
			want = ClassBug
		}
		if err != nil || class != want {
			t.Errorf("%s: ClassOf = %v, %v; want %v", tt.name, class, err, want)
		}
		if _, err := Lookup(Intake, Ready, class, TriggerCreated); filed && err != nil {
			t.Errorf("%s: intake → ready on created: %v; want its row", tt.name, err)
		}
	}
	m, ok := OriginMarker("Main is broken.\n\n" + bug)
	if o, whole := OriginOf(m); !ok || !whole || o != body {
		t.Errorf("OriginMarker, OriginOf = %+v, %t, %+v, %t; want main's failure's marker", m, ok, o, whole)
	}
}
