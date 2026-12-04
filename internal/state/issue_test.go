package state

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
)

const slug = "issuedog"

var (
	appBot  = github.Author{Login: slug + "[bot]", Type: "Bot"}
	owner   = github.Author{Login: "owner", Type: "User"}
	mallory = github.Author{Login: "mallory", Type: "User"}
)

func clean(int64) bool { return false }

func dirtyIDs(ids ...int64) func(int64) bool {
	return func(id int64) bool {
		for _, d := range ids {
			if d == id {
				return true
			}
		}
		return false
	}
}

// snap is an issue whose comments, by is[i] with body bodies[i], have IDs 1, 2, ...
func snap(body string, by []github.Author, bodies ...string) *github.Snapshot {
	s := &github.Snapshot{Number: 7, Author: appBot, Body: body}
	for i, b := range bodies {
		s.Comments = append(s.Comments, github.Comment{ID: int64(i + 1), Author: by[i], Body: b})
	}
	return s
}

func TestDeriveStage(t *testing.T) {
	const (
		toClarifying = "<!-- issuedog:transition from=intake to=clarifying cmd=10 -->"
		toSpecReview = "<!-- issuedog:transition from=clarifying to=spec-review run=ab -->"
	)
	edited := snap("", []github.Author{appBot, appBot}, toClarifying, toSpecReview)
	// Edits don't decide: dirty does (SPEC §5.1).
	edited.Comments[1].Edit = github.Edit{By: mallory, At: time.Unix(5, 0)}
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Stage
	}{
		{"no marker is intake", snap("", nil), clean, Intake},
		{"the latest marker wins", snap("", []github.Author{appBot, appBot}, toClarifying, toSpecReview), clean, SpecReview},
		{"a dirty marker falls back to the one before", snap("", []github.Author{appBot, appBot}, toClarifying, toSpecReview), dirtyIDs(2), Clarifying},
		{"clean App content counts, whoever edited it", edited, clean, SpecReview},
		{"a trusted user's marker is ignored", snap("", []github.Author{appBot, owner}, toClarifying, toSpecReview), clean, Clarifying},
		{"an escaped marker is ignored", snap("", []github.Author{appBot, appBot}, toClarifying, github.Escape(toSpecReview)), clean, Clarifying},
		{"a marker to no stage is ignored", snap("", []github.Author{appBot, appBot}, toClarifying, "<!-- issuedog:transition to=nowhere cmd=3 -->"), clean, Clarifying},
		{"a closing marker counts", snap("", []github.Author{appBot, appBot}, toClarifying, "<!-- issuedog:transition from=clarifying to=closed cmd=4 -->"), clean, Closed},
		{"only a transition marker sets the stage", snap("", []github.Author{appBot, appBot}, toClarifying, "<!-- issuedog:reply cmd=4 reason=rejected to=planning -->"), clean, Clarifying},
		{"a body marker counts", snap(toClarifying, nil), clean, Clarifying},
		{"a dirty body is skipped", snap(toClarifying, nil), dirtyIDs(BodyID), Intake},
	} {
		if got := Derive(tt.s, slug, tt.dirty).Stage; got != tt.want {
			t.Errorf("%s: stage = %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestDeriveKeysAndErrors(t *testing.T) {
	s := snap("", []github.Author{appBot, appBot, appBot, owner, appBot},
		"<!-- issuedog:transition from=intake to=clarifying cmd=10 --><!-- issuedog:transition from=clarifying to=clarifying cmd=r11 run=ab -->",
		"<!-- issuedog:transition from=held to=clarifying by=owner event=12 -->",
		"<!-- issuedog:reply cmd=13 reason=rejected --><!-- issuedog:error kind=transition key=14 -->"+
			"<!-- issuedog:error kind=disagreement key=18 --><!-- issuedog:error key=19 ack=r20 -->",
		"<!-- issuedog:transition from=clarifying to=ready cmd=15 --><!-- issuedog:error kind=transition key=16 -->",
		"<!-- issuedog:transition from=clarifying to=ready cmd=17 -->")
	is := Derive(s, slug, dirtyIDs(5))
	wantKeys := map[Key]bool{CmdKey(10): true, ReactionKey(11): true, {"run", "ab"}: true, {"event", "12"}: true, CmdKey(13): true}
	if !reflect.DeepEqual(is.Keys, wantKeys) {
		t.Errorf("keys = %v, want %v", is.Keys, wantKeys)
	}
	for _, tt := range []struct {
		kind, key string
		want      bool
	}{
		{"transition", "14", true},
		{"disagreement", "14", false}, // the same key, another kind
		{"disagreement", "18", true},
		{"transition", "18", false},
		{"transition", "19", true}, // an ack covers its key for every kind
		{"disagreement", "19", true},
		{"transition", "16", false}, // a trusted user's marker
	} {
		if got := is.Reported(tt.kind, tt.key); got != tt.want {
			t.Errorf("Reported(%s, %s) = %v, want %v", tt.kind, tt.key, got, tt.want)
		}
	}
	for _, tt := range []struct {
		k    Key
		want bool
	}{
		{CmdKey(10), true}, {ReactionKey(11), true}, {Key{"run", "ab"}, true}, {Key{"event", "12"}, true},
		{CmdKey(13), false}, // a reply, not a transition
		{CmdKey(15), false}, // a trusted user's marker
		{CmdKey(17), false}, // dirty
		{Key{"cmd", ""}, false},
	} {
		if got := is.Moved(tt.k); got != tt.want {
			t.Errorf("Moved(%+v) = %v, want %v", tt.k, got, tt.want)
		}
	}
	if is.Stage != Clarifying {
		t.Errorf("stage = %s, want clarifying", is.Stage)
	}
}

func TestDeriveItem(t *testing.T) {
	const origin = "<!-- issuedog:origin plan=#5 rev=1 item=T4 -->"
	held := "<!-- issuedog:transition from=in-progress to=held at=in-progress cmd=3 -->"
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Item
	}{
		{"origin in the body", snap(origin, nil), clean, Item{FromPlan: true}},
		{"origin in a dirty body", snap(origin, nil), dirtyIDs(BodyID), Item{}},
		{"origin in a comment", snap("", []github.Author{appBot}, origin), clean, Item{FromPlan: true}},
		{"origin in a dirty comment", snap("", []github.Author{appBot}, origin), dirtyIDs(1), Item{}},
		{"origin in someone else's comment", snap("", []github.Author{owner}, origin), clean, Item{}},
		// FromPlan follows Origin (#290): a marker with a plan but no rev
		// isn't a whole one, so it gives neither.
		{"a broken origin in the body", snap("<!-- issuedog:origin plan=#5 item=T4 -->", nil), clean, Item{}},
		{"a broken origin in a comment", snap("", []github.Author{appBot}, "<!-- issuedog:origin plan=#5 item=T4 -->"), clean, Item{}},
		{"a held task reached ready", snap("", []github.Author{appBot}, held), clean, Item{ReachedReady: true}},
		{"a dirty marker doesn't reach ready", snap("", []github.Author{appBot}, held), dirtyIDs(1), Item{}},
		{"leaving a hold carries at", snap("", []github.Author{appBot}, "<!-- issuedog:transition from=held to=clarifying at=in-progress cmd=4 -->"), clean, Item{ReachedReady: true}},
	} {
		tt.s.Type, tt.s.Parent = "task", 3
		tt.want.Type, tt.want.HasParent = "task", true
		if got := Derive(tt.s, slug, tt.dirty).Item; got != tt.want {
			t.Errorf("%s: item = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// Derive reads Origin from the App's whole origin marker in a clean body
// (#270): plan, rev, item and the body as its comment, whatever other
// fields the marker has. A body someone else edited last, a dirty body, a
// marker that isn't the App's or an escaped one, and one that lacks a
// field or has a bad one, give the zero Origin. One in a clean App comment
// counts (#290): TestDeriveOriginAnywhere has where it's read from.
func TestDeriveOrigin(t *testing.T) {
	t.Parallel()
	const origin = "<!-- issuedog:origin plan=#248 rev=1 item=T4 -->"
	want := Origin{Plan: 248, Rev: 1, Item: "T4", Comment: BodyID}
	byApp := snap("The task.\n\n"+origin, nil)
	byApp.BodyEdit = github.Edit{By: appBot, At: time.Unix(5, 0)}
	byOwner := snap("The task.\n\n"+origin, nil)
	byOwner.BodyEdit = github.Edit{By: owner, At: time.Unix(5, 0)}
	byMallory := snap("The task.\n\n"+origin, nil)
	byMallory.Author = mallory
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Origin
	}{
		{"a clean App marker", snap("The task.\n\n"+origin, nil), clean, want},
		{"other fields", snap("<!-- issuedog:origin extra=x plan=#248 rev=1 item=T4 v=2 -->", nil), clean, want},
		{"check fields", snap("<!-- issuedog:origin check=label plan=#248 rev=1 item=T4 value=a%20b -->", nil), clean,
			Origin{Plan: 248, Rev: 1, Item: "T4", Comment: BodyID, Check: Check{Kind: CheckLabel, Value: "a b"}}},
		{"a body the App edited last", byApp, clean, want},
		{"the first whole marker", snap("<!-- issuedog:origin plan=#248 rev=0 item=T1 -->"+origin+"<!-- issuedog:origin plan=#9 rev=2 item=S1 -->", nil), clean, want},
		{"a body someone else edited last", byOwner, clean, Origin{}},
		{"a dirty body", snap(origin, nil), dirtyIDs(BodyID), Origin{}},
		{"a marker that isn't the App's", byMallory, clean, Origin{}},
		{"an escaped marker", snap(github.Escape(origin), nil), clean, Origin{}},
		{"a marker in a comment", snap("", []github.Author{appBot}, origin), clean, Origin{Plan: 248, Rev: 1, Item: "T4", Comment: 1}},
		{"no marker", snap("The task.", nil), clean, Origin{}},
		{"no #", snap("<!-- issuedog:origin plan=248 rev=1 item=T4 -->", nil), clean, Origin{}},
		{"plan 0", snap("<!-- issuedog:origin plan=#0 rev=1 item=T4 -->", nil), clean, Origin{}},
		{"a plan that isn't a number", snap("<!-- issuedog:origin plan=#x rev=1 item=T4 -->", nil), clean, Origin{}},
		{"no plan", snap("<!-- issuedog:origin rev=1 item=T4 -->", nil), clean, Origin{}},
		{"rev 0", snap("<!-- issuedog:origin plan=#248 rev=0 item=T4 -->", nil), clean, Origin{}},
		{"a rev that isn't a number", snap("<!-- issuedog:origin plan=#248 rev=r1 item=T4 -->", nil), clean, Origin{}},
		{"no item", snap("<!-- issuedog:origin plan=#248 rev=1 -->", nil), clean, Origin{}},
		{"another kind", snap("<!-- issuedog:revision plan=#248 rev=1 item=T4 -->", nil), clean, Origin{}},
	} {
		if got := Derive(tt.s, slug, tt.dirty).Origin; got != tt.want {
			t.Errorf("%s: origin = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// Derive reads Origin from the body while its markers are read, and else
// from the newest clean App comment with a whole marker, whoever wrote or
// edited the body (#290); FromPlan follows it. The body's marker wins over
// a comment's. A marker in a dirty App comment, in a comment that isn't
// the App's, or an escaped one, counts for nothing, and neither does one
// that isn't whole, so an older comment's whole one counts instead. A
// human task's marker, with human=1, is read as any other.
func TestDeriveOriginAnywhere(t *testing.T) {
	t.Parallel()
	const (
		origin  = "<!-- issuedog:origin plan=#195 rev=1 item=T1 -->"
		human   = "<!-- issuedog:origin plan=#195 rev=1 item=T9 human=1 -->"
		revised = "<!-- issuedog:origin plan=#195 rev=2 item=T1 -->"
	)
	body := Origin{Plan: 195, Rev: 1, Item: "T1", Comment: BodyID}
	in := func(o Origin, id int64) Origin { o.Comment = id; return o }
	// An App-filed task whose body someone else edited last, after comments.
	editedBy := func(by github.Author, bodyText string, authors []github.Author, comments ...string) *github.Snapshot {
		s := snap(bodyText, authors, comments...)
		s.BodyEdit = github.Edit{By: by, At: time.Unix(5, 0)}
		return s
	}
	// An issue whose body a person wrote, after comments.
	personal := func(authors []github.Author, comments ...string) *github.Snapshot {
		s := snap("The story, by a person.", authors, comments...)
		s.Author = owner
		return s
	}
	app, app2 := []github.Author{appBot}, []github.Author{appBot, appBot}
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Origin
	}{
		{"a clean body", snap("The task.\n\n"+origin, nil), clean, body},
		{"a body a trusted user edited, with an App comment", editedBy(owner, "The task, edited.", app, origin), clean, in(body, 1)},
		{"a body the trusted user edited that keeps the marker", editedBy(owner, "The task, edited.\n\n"+origin, app, revised),
			clean, Origin{Plan: 195, Rev: 2, Item: "T1", Comment: 1}},
		{"a dirty body, with an App comment", snap("The task.\n\n"+revised, app, origin), dirtyIDs(BodyID), in(body, 1)},
		{"a body a person wrote, with an App comment", personal(app, "Adopted.\n\n"+origin), clean, in(body, 1)},
		{"a human task's comment with human=1", editedBy(owner, "The task, edited.", app, human), clean,
			Origin{Plan: 195, Rev: 1, Item: "T9", Comment: 1, Human: true}},
		{"a dirty App comment", editedBy(owner, "The task, edited.", app, origin), dirtyIDs(1), Origin{}},
		{"a comment that isn't the App's", personal([]github.Author{owner}, origin), clean, Origin{}},
		{"an untrusted user's comment", editedBy(owner, "The task, edited.", []github.Author{mallory}, origin), clean, Origin{}},
		{"an escaped marker in an App comment", personal(app, github.Escape(origin)), clean, Origin{}},
		{"two App comments", personal(app2, origin, revised), clean, Origin{Plan: 195, Rev: 2, Item: "T1", Comment: 2}},
		{"two App comments, the newer dirty", personal(app2, origin, revised), dirtyIDs(2), in(body, 1)},
		{"two App comments, the newer not whole", personal(app2, origin, "<!-- issuedog:origin plan=#195 item=T1 -->"), clean, in(body, 1)},
		{"a body and a comment that are both read", snap("The task.\n\n"+origin, app, revised), clean, body},
		{"a body the App edited last and a comment", editedBy(appBot, "The task.\n\n"+origin, app, revised), clean, body},
		{"no marker anywhere", personal(app, "A comment."), clean, Origin{}},
	} {
		is := Derive(tt.s, slug, tt.dirty)
		if is.Origin != tt.want {
			t.Errorf("%s: origin = %+v, want %+v", tt.name, is.Origin, tt.want)
		}
		if is.Item.FromPlan != (tt.want.Plan != 0) {
			t.Errorf("%s: FromPlan = %v, want %v", tt.name, is.Item.FromPlan, tt.want.Plan != 0)
		}
	}
}

// Derive reads Origin.Check from the check fields of the App's whole
// origin marker in a clean body (#283), with Human beside it. A plain-text
// task's marker has none, and a check on a marker that isn't read gives
// none: in a dirty body, a body someone else edited last, someone else's
// marker, one in someone else's comment, an escaped one, or one that isn't
// whole. Fields that don't record a whole check (checkOf), even a value or
// contains with no check, give the CheckUnreadable Check, which fails, not
// the zero Check, which passes. Since #290, a marker in the App's clean
// comment is read when the body has none, as a reposted origin (#291) is,
// check fields and all.
func TestDeriveOriginCheck(t *testing.T) {
	t.Parallel()
	const file = "<!-- issuedog:origin plan=#250 rev=1 item=T3 human=1 check=file value=docs/a%20b.md contains=%3C!--%25 -->"
	want := Check{Kind: CheckFile, Value: "docs/a b.md", Contains: "<!--%"}
	unreadable := Check{Kind: CheckUnreadable}
	byApp := snap("The task.\n\n"+file, nil)
	byApp.BodyEdit = github.Edit{By: appBot, At: time.Unix(5, 0)}
	byOwner := snap("The task.\n\n"+file, nil)
	byOwner.BodyEdit = github.Edit{By: owner, At: time.Unix(5, 0)}
	byMallory := snap("The task.\n\n"+file, nil)
	byMallory.Author = mallory
	origin := func(fields string) *github.Snapshot {
		return snap("<!-- issuedog:origin plan=#250 rev=1 item=T3 human=1 "+fields+" -->", nil)
	}
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Check
	}{
		{"a file check", snap("The task.\n\n"+file, nil), clean, want},
		{"a body the App edited last", byApp, clean, want},
		{"each kind", origin("check=ruleset value=ci%2Ftest"), clean, Check{Kind: CheckRuleset, Value: "ci/test"}},
		{"a file check with no contains", origin("check=file value=go.mod"), clean, Check{Kind: CheckFile, Value: "go.mod"}},
		{"plain text", origin(""), clean, Check{}},
		{"plain text with a field that isn't a check's", origin("note=x"), clean, Check{}},
		{"a dirty body", snap(file, nil), dirtyIDs(BodyID), Check{}},
		{"a body someone else edited last", byOwner, clean, Check{}},
		{"a marker that isn't the App's", byMallory, clean, Check{}},
		{"a marker in the App's comment, the body having none", snap("", []github.Author{appBot}, file), clean, want},
		{"a marker in someone else's comment", snap("", []github.Author{mallory}, file), clean, Check{}},
		{"an escaped marker", snap(github.Escape(file), nil), clean, Check{}},
		{"a marker with no item", snap("<!-- issuedog:origin plan=#250 rev=1 check=label value=x -->", nil), clean, Check{}},
		{"an unknown kind", origin("check=app-installed value=o"), clean, unreadable},
		{"an unreadable kind written as one", origin("check=unreadable value=o"), clean, unreadable},
		{"no value", origin("check=label"), clean, unreadable},
		{"a value that doesn't decode", origin("check=label value=50%"), clean, unreadable},
		{"a value cut short", origin("check=label value=a%2"), clean, unreadable},
		{"contains on a label check", origin("check=label value=x contains=y"), clean, unreadable},
		{"contains that doesn't decode", origin("check=file value=x contains=%zz"), clean, unreadable},
		{"a value with no check", origin("value=x"), clean, unreadable},
		{"contains with no check", origin("contains=x"), clean, unreadable},
	} {
		is := Derive(tt.s, slug, tt.dirty)
		if is.Origin.Check != tt.want {
			t.Errorf("%s: Origin.Check = %+v, want %+v", tt.name, is.Origin.Check, tt.want)
		}
		if tt.want != (Check{}) && (!is.Origin.Human || !is.Item.Human) {
			t.Errorf("%s: Origin.Human = %v, Item.Human = %v, want true", tt.name, is.Origin.Human, is.Item.Human)
		}
	}
}

// CreatedRecord reads the record of a plan revision's children (#277):
// the latest clean created marker of the App's for that revision, with
// its children in order. A dirty record, another revision's, one that
// isn't the App's or is escaped, and one whose children don't all read
// back as numbers above 0, count for nothing. children=none, alone, is a
// record with no children.
func TestCreatedRecord(t *testing.T) {
	t.Parallel()
	const rec = "I've created the children of plan rev 1:\n- T1 #12: One\n- T2 #13: Two\n\n<!-- issuedog:created rev=1 children=12,13 -->"
	app := []github.Author{appBot}
	for _, tt := range []struct {
		name   string
		s      *github.Snapshot
		dirty  func(int64) bool
		rev    int
		want   []int
		wantOK bool
	}{
		{"a clean record", snap("", app, rec), clean, 1, []int{12, 13}, true},
		{"one child", snap("", app, "<!-- issuedog:created rev=1 children=7 -->"), clean, 1, []int{7}, true},
		{"a dirty record", snap("", app, rec), dirtyIDs(1), 1, nil, false},
		{"another revision's", snap("", app, rec), clean, 2, nil, false},
		{"the latest of two", snap("", []github.Author{appBot, appBot}, rec, "<!-- issuedog:created rev=1 children=12,13,14 -->"), clean, 1, []int{12, 13, 14}, true},
		{"a clean one before a dirty one", snap("", []github.Author{appBot, appBot}, rec, "<!-- issuedog:created rev=1 children=9 -->"), dirtyIDs(2), 1, []int{12, 13}, true},
		{"the one for its revision", snap("", []github.Author{appBot, appBot}, rec, "<!-- issuedog:created rev=2 children=20 -->"), clean, 1, []int{12, 13}, true},
		{"someone else's", snap("", []github.Author{mallory}, rec), clean, 1, nil, false},
		{"an escaped one", snap("", app, github.Escape(rec)), clean, 1, nil, false},
		{"no children", snap("", app, "<!-- issuedog:created rev=1 -->"), clean, 1, nil, false},
		{"a child that isn't a number", snap("", app, "<!-- issuedog:created rev=1 children=12,x -->"), clean, 1, nil, false},
		{"child 0", snap("", app, "<!-- issuedog:created rev=1 children=12,0 -->"), clean, 1, nil, false},
		{"an empty child", snap("", app, "<!-- issuedog:created rev=1 children=12,,13 -->"), clean, 1, nil, false},
		{"another kind", snap("", app, "<!-- issuedog:origin rev=1 children=12 -->"), clean, 1, nil, false},
		{"none", snap("", app, "Hello."), clean, 1, nil, false},
		// A revision that leaves no child to list (#297) stands, with none.
		{"children=none", snap("", app, "<!-- issuedog:created rev=2 children=none -->"), clean, 2, []int{}, true},
		{"none among numbers", snap("", app, "<!-- issuedog:created rev=2 children=12,none -->"), clean, 2, nil, false},
		{"a dirty children=none", snap("", app, "<!-- issuedog:created rev=2 children=none -->"), dirtyIDs(1), 2, nil, false},
	} {
		got, ok := CreatedRecord(Derive(tt.s, slug, tt.dirty), tt.rev)
		if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: CreatedRecord = %v, %v; want %v, %v", tt.name, got, ok, tt.want, tt.wantOK)
		}
	}
}

// FiledRecord reads the latest clean filed record of a run's pass, as
// CreatedRecord reads a plan's: not a dirty one, nor another run's, nor
// one whose follow-ups don't all read back as numbers above 0, nor one of
// children=none, which a pass with candidates never names.
func TestFiledRecord(t *testing.T) {
	t.Parallel()
	const rec = "I've filed the follow-ups of this pass:\n- F1 #12: One\n- F2 #13: Two\n\n<!-- issuedog:filed run=r1 children=12,13 -->"
	app := []github.Author{appBot}
	for _, tt := range []struct {
		name   string
		s      *github.Snapshot
		dirty  func(int64) bool
		run    string
		want   []int
		wantOK bool
	}{
		{"a clean record", snap("", app, rec), clean, "r1", []int{12, 13}, true},
		{"a dirty record", snap("", app, rec), dirtyIDs(1), "r1", nil, false},
		{"another run's", snap("", app, rec), clean, "r2", nil, false},
		{"no run asked for", snap("", app, "<!-- issuedog:filed children=12 -->"), clean, "", nil, false},
		{"the latest of two", snap("", []github.Author{appBot, appBot}, rec, "<!-- issuedog:filed run=r1 children=12,14 -->"), clean, "r1", []int{12, 14}, true},
		{"a clean one before a dirty one", snap("", []github.Author{appBot, appBot}, rec, "<!-- issuedog:filed run=r1 children=9 -->"), dirtyIDs(2), "r1", []int{12, 13}, true},
		{"someone else's", snap("", []github.Author{mallory}, rec), clean, "r1", nil, false},
		{"an escaped one", snap("", app, github.Escape(rec)), clean, "r1", nil, false},
		{"no children", snap("", app, "<!-- issuedog:filed run=r1 -->"), clean, "r1", nil, false},
		{"a follow-up that isn't a number", snap("", app, "<!-- issuedog:filed run=r1 children=12,x -->"), clean, "r1", nil, false},
		{"follow-up 0", snap("", app, "<!-- issuedog:filed run=r1 children=0 -->"), clean, "r1", nil, false},
		{"children=none", snap("", app, "<!-- issuedog:filed run=r1 children=none -->"), clean, "r1", nil, false},
		{"a plan's record", snap("", app, "<!-- issuedog:created run=r1 children=12 -->"), clean, "r1", nil, false},
	} {
		got, ok := FiledRecord(Derive(tt.s, slug, tt.dirty), tt.run)
		if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: FiledRecord = %v, %v; want %v, %v", tt.name, got, ok, tt.want, tt.wantOK)
		}
	}
}

// Derive reads the latest triage marker that counts, and its comment: not
// a dirty one, nor one in the body or by anyone but the App.
func TestDeriveTriage(t *testing.T) {
	const (
		flag = "<!-- issuedog:triage verdict=ask run=a recommend=handle -->"
		left = "<!-- issuedog:triage verdict=leave cmd=r9 -->"
	)
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  TriageVerdict
	}{
		{"none", snap("", []github.Author{appBot}, "hello"), clean, TriageVerdict{}},
		{"a flag", snap("", []github.Author{appBot}, flag), clean, TriageVerdict{Verdict: "ask", Recommend: "handle", Comment: 1}},
		{"the latest wins", snap("", []github.Author{appBot, appBot}, flag, left), clean, TriageVerdict{Verdict: "leave", Comment: 2}},
		{"a dirty one falls back to the one before", snap("", []github.Author{appBot, appBot}, flag, left), dirtyIDs(2),
			TriageVerdict{Verdict: "ask", Recommend: "handle", Comment: 1}},
		{"a trusted user's is ignored", snap("", []github.Author{appBot, owner}, flag, left), clean,
			TriageVerdict{Verdict: "ask", Recommend: "handle", Comment: 1}},
		{"one in the body is ignored", snap(left, nil), clean, TriageVerdict{}},
		{"a transition after it leaves it the latest", snap("", []github.Author{appBot, appBot}, flag,
			"<!-- issuedog:transition from=intake to=clarifying cmd=r5 -->"), clean, TriageVerdict{Verdict: "ask", Recommend: "handle", Comment: 1}},
	} {
		if got := Derive(tt.s, slug, tt.dirty).Triage; got != tt.want {
			t.Errorf("%s: triage = %+v, want %+v", tt.name, got, tt.want)
		}
	}
	if keys := Derive(snap("", []github.Author{appBot}, left), slug, clean).Keys; !keys[ReactionKey(9)] {
		t.Errorf("keys = %v, want the triage marker's cmd=r9", keys)
	}
}

// An ack names its error's kind and covers only that kind and key. One with
// no kind, from before acks named one, covers its key for every kind (SPEC
// §5). An ack reply isn't a posted error, and one that doesn't count
// covers nothing.
func TestDeriveAcksByKind(t *testing.T) {
	s := snap("", []github.Author{appBot, appBot, owner, appBot},
		"<!-- issuedog:error kind=attempts key=5 --><!-- issuedog:error kind=transition key=5 --><!-- issuedog:error kind=labels key=6 -->"+
			// An error with no kind, and markers of other kinds, are neither.
			"<!-- issuedog:error key=24 --><!-- issuedog:revert kind=labels key=25 --><!-- issuedog:reply kind=type key=26 ack=r27 -->",
		"<!-- issuedog:error kind=attempts key=5 ack=r9 --><!-- issuedog:error key=6 ack=r10 --><!-- issuedog:error kind=type ack=r13 -->",
		"<!-- issuedog:error kind=disagreement key=7 ack=r11 -->",
		"<!-- issuedog:error kind=disagreement key=8 ack=r12 -->")
	is := Derive(s, slug, dirtyIDs(4))
	wantAcks := map[ErrorKey]bool{{"attempts", "5"}: true, {"", "6"}: true}
	if !reflect.DeepEqual(is.Acks, wantAcks) {
		t.Errorf("acks = %v, want %v", is.Acks, wantAcks)
	}
	wantErrors := map[ErrorKey]int64{{"attempts", "5"}: 1, {"transition", "5"}: 1, {"labels", "6"}: 1}
	if !reflect.DeepEqual(is.Errors, wantErrors) {
		t.Errorf("errors = %v, want %v; an ack reply isn't a posted error", is.Errors, wantErrors)
	}
	for _, tt := range []struct {
		kind, key       string
		acked, reported bool
	}{
		{"attempts", "5", true, true},
		{"transition", "5", false, true}, // posted, but the ack is of another kind
		{"type", "5", false, false},      // neither posted nor acknowledged
		{"labels", "6", true, true},      // a kindless ack covers every kind
		{"type", "6", true, true},
		{"", "6", true, true},
		{"attempts", "60", false, false},
		{"disagreement", "7", false, false}, // a trusted user's marker
		{"disagreement", "8", false, false}, // dirty
		{"type", "", false, false},          // an ack with no key
	} {
		if got := is.Acked(tt.kind, tt.key); got != tt.acked {
			t.Errorf("Acked(%s, %s) = %v, want %v", tt.kind, tt.key, got, tt.acked)
		}
		if got := is.Reported(tt.kind, tt.key); got != tt.reported {
			t.Errorf("Reported(%s, %s) = %v, want %v", tt.kind, tt.key, got, tt.reported)
		}
	}
}

// Derive records each state error's comment, the earliest that carries it
// and counts, and the comment holding the latest transition that counts,
// so a later reader can tell an error posted before a transition from one
// posted after it (SPEC §5.3).
func TestDeriveErrorAndTransitionComments(t *testing.T) {
	const (
		toClarifying = "<!-- issuedog:transition from=intake to=clarifying cmd=10 -->"
		toSpecReview = "<!-- issuedog:transition from=clarifying to=spec-review run=a -->"
		toPlanning   = "<!-- issuedog:transition from=spec-review to=planning cmd=r30 -->"
		before       = "<!-- issuedog:error kind=transition key=20 -->"
		after        = "<!-- issuedog:error kind=disagreement key=21 -->"
		attempts     = "<!-- issuedog:error kind=attempts key=22 -->"
		owners       = "<!-- issuedog:error kind=labels key=23 --><!-- issuedog:transition from=spec-review to=planning cmd=31 -->"
		reply        = "<!-- issuedog:reply cmd=32 reason=rejected to=planning -->"
		nowhere      = "<!-- issuedog:transition to=nowhere cmd=33 -->"
	)
	s := snap("", []github.Author{appBot, appBot, appBot, appBot, appBot, appBot, owner, appBot, appBot, appBot},
		toClarifying, // 1
		before,       // 2
		toSpecReview, // 3
		after+before, // 4: the same error again keeps comment 2
		toPlanning,   // 5: dirty, so not the latest transition
		attempts,     // 6: dirty
		owners,       // 7: a trusted user's markers
		attempts,     // 8: posted again, after the dirty one
		reply,        // 9: not a transition
		nowhere)      // 10: a transition to no stage
	is := Derive(s, slug, dirtyIDs(5, 6))
	if is.Stage != SpecReview || is.TransitionComment != 3 {
		t.Errorf("stage %s from comment %d, want spec-review from comment 3", is.Stage, is.TransitionComment)
	}
	want := map[ErrorKey]int64{{"transition", "20"}: 2, {"disagreement", "21"}: 4, {"attempts", "22"}: 8}
	if !reflect.DeepEqual(is.Errors, want) {
		t.Errorf("errors = %v, want %v", is.Errors, want)
	}
	if b, a := is.Errors[ErrorKey{"transition", "20"}], is.Errors[ErrorKey{"disagreement", "21"}]; b >= is.TransitionComment || a <= is.TransitionComment {
		t.Errorf("errors in comments %d and %d, transition in %d; want the first before it and the second after", b, a, is.TransitionComment)
	}
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  int64
		stage Stage
	}{
		{"no transition", snap("", []github.Author{appBot}, before), clean, 0, Intake},
		{"a transition in the body", snap(toClarifying, []github.Author{appBot}, before), clean, BodyID, Clarifying},
		{"a comment's after the body's", snap(toClarifying, []github.Author{appBot, appBot}, before, toSpecReview), clean, 2, SpecReview},
		{"a dirty latest falls back to the one before", snap("", []github.Author{appBot, appBot}, toClarifying, toSpecReview), dirtyIDs(2), 1, Clarifying},
		{"a hold counts", snap("", []github.Author{appBot, appBot}, toClarifying,
			"<!-- issuedog:transition from=clarifying to=held at=clarifying reason=owner cmd=5 -->"), clean, 2, Held},
		{"a close counts", snap("", []github.Author{appBot, appBot}, toClarifying,
			"<!-- issuedog:transition from=clarifying to=closed cmd=5 -->"), clean, 2, Closed},
		{"its comment, not its seen", snap("", []github.Author{appBot, appBot, appBot}, toClarifying, "a question",
			"<!-- issuedog:transition from=clarifying to=spec-review run=b seen=2 -->"), clean, 3, SpecReview},
	} {
		if is := Derive(tt.s, slug, tt.dirty); is.TransitionComment != tt.want || is.Stage != tt.stage {
			t.Errorf("%s: stage %s from comment %d, want %s from comment %d", tt.name, is.Stage, is.TransitionComment, tt.stage, tt.want)
		}
	}
	// An error in the body, which the App doesn't post there, is still read.
	if errs := Derive(snap(before, nil), slug, clean).Errors; !reflect.DeepEqual(errs, map[ErrorKey]int64{{"transition", "20"}: BodyID}) {
		t.Errorf("errors = %v, want the body's", errs)
	}
	if errs := Derive(snap(before, nil), slug, dirtyIDs(BodyID)).Errors; len(errs) != 0 {
		t.Errorf("errors = %v, want none from a dirty body", errs)
	}
}

// An ack that names its kind makes Reported true with no clean error
// posted, as when the error comment went dirty after the ack: the error
// is never posted again (SPEC §5.3). It covers no other kind.
func TestErrAckReported(t *testing.T) {
	s := snap("", []github.Author{appBot, appBot},
		"<!-- issuedog:error kind=transition key=5 -->",
		"<!-- issuedog:error kind=transition key=5 ack=r9 -->")
	is := Derive(s, slug, dirtyIDs(1))
	if len(is.Errors) != 0 {
		t.Fatalf("errors = %v, want none: the error comment is dirty", is.Errors)
	}
	for _, tt := range []struct {
		kind, key string
		want      bool
	}{
		{"transition", "5", true},
		{"disagreement", "5", false},
		{"transition", "6", false},
	} {
		if got := is.Reported(tt.kind, tt.key); got != tt.want {
			t.Errorf("Reported(%s, %s) = %v, want %v", tt.kind, tt.key, got, tt.want)
		}
	}
}

// Derive reads Origin.Human, and so Item.Human, from human=1 on the App's
// whole origin marker in a clean body (#275), and a task with a parent
// that has it is a human task. Any other value, or none, isn't human; nor
// is human=1 on a marker that isn't read: in a dirty body, a body someone
// else edited last, someone else's marker, or one that isn't whole. Since
// #290, a marker in a clean App comment is read when the body has none.
func TestDeriveOriginHuman(t *testing.T) {
	t.Parallel()
	const human = "<!-- issuedog:origin plan=#249 rev=1 item=T3 human=1 -->"
	byOwner := snap("The task.\n\n"+human, nil)
	byOwner.BodyEdit = github.Edit{By: owner, At: time.Unix(5, 0)}
	byMallory := snap("The task.\n\n"+human, nil)
	byMallory.Author = mallory
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  bool
	}{
		{"human=1", snap("The task.\n\n"+human, nil), clean, true},
		{"human=1 among check fields", snap("<!-- issuedog:origin plan=#249 rev=1 item=T3 human=1 check=label value=a%20b -->", nil), clean, true},
		{"no human", snap("<!-- issuedog:origin plan=#249 rev=1 item=T3 -->", nil), clean, false},
		{"human=0", snap("<!-- issuedog:origin plan=#249 rev=1 item=T3 human=0 -->", nil), clean, false},
		{"human=true", snap("<!-- issuedog:origin plan=#249 rev=1 item=T3 human=true -->", nil), clean, false},
		{"a dirty body", snap(human, nil), dirtyIDs(BodyID), false},
		{"a body someone else edited last", byOwner, clean, false},
		{"a marker that isn't the App's", byMallory, clean, false},
		{"a marker in an App comment, with none in the body (#290)", snap("", []github.Author{appBot}, human), clean, true},
		{"an escaped marker", snap(github.Escape(human), nil), clean, false},
		{"a marker with no item", snap("<!-- issuedog:origin plan=#249 rev=1 human=1 -->", nil), clean, false},
		{"a later marker's human=1", snap("<!-- issuedog:origin plan=#249 rev=1 item=T3 -->"+human, nil), clean, false},
	} {
		tt.s.Type, tt.s.Parent = "task", 249
		is := Derive(tt.s, slug, tt.dirty)
		if is.Origin.Human != tt.want || is.Item.Human != tt.want {
			t.Errorf("%s: Origin.Human = %v, Item.Human = %v, want %v", tt.name, is.Origin.Human, is.Item.Human, tt.want)
		}
		want := ClassTask
		if tt.want {
			want = ClassHumanTask
		}
		if c, err := ClassOf(is.Item); is.Item.FromPlan && (err != nil || c != want) {
			t.Errorf("%s: class = %s, %v; want %s", tt.name, c, err, want)
		}
	}
	is := Derive(snap("The task.\n\n"+human, nil), slug, clean)
	if want := (Origin{Plan: 249, Rev: 1, Item: "T3", Comment: BodyID, Human: true}); is.Origin != want {
		t.Errorf("origin = %+v, want %+v", is.Origin, want)
	}
}

// Derive records the comment that holds each marker that counts, BodyID
// for the body's, so a marker's comment can be found by its index, and a
// dirty comment's markers, which don't count, take no index. An index
// with no ID recorded, as in an Issue built by hand, has none.
func TestDeriveMarkerComments(t *testing.T) {
	t.Parallel()
	const (
		origin = "<!-- issuedog:origin plan=#3 rev=1 item=T1 -->"
		moved  = "<!-- issuedog:transition from=intake to=ready event=5 -->"
		picked = "<!-- issuedog:transition from=ready to=in-progress event=s2 -->"
	)
	s := snap(origin, []github.Author{appBot, appBot, appBot}, moved, picked, picked)
	is := Derive(s, slug, func(id int64) bool { return id == 3 })
	if want := []int64{BodyID, 1, 2}; !reflect.DeepEqual(is.MarkerComments, want) || len(is.Markers) != len(want) {
		t.Fatalf("markers %v in comments %v; want 3, in %v", is.Markers, is.MarkerComments, want)
	}
	for i, want := range []int64{BodyID, 1, 2} {
		if got, ok := is.MarkerComment(i); !ok || got != want {
			t.Errorf("MarkerComment(%d) = %d, %t; want %d, true", i, got, ok, want)
		}
	}
	for _, i := range []int{-1, 3} {
		if got, ok := is.MarkerComment(i); ok {
			t.Errorf("MarkerComment(%d) = %d, true; want none", i, got)
		}
	}
	if got, ok := (Issue{Markers: is.Markers}).MarkerComment(1); ok {
		t.Errorf("an Issue built by hand: MarkerComment(1) = %d, true; want none", got)
	}
}

// FollowUpOf reads an origin marker naming a verify, with all three of its
// fields: a plan's origin, another kind of marker, and a field that's missing
// or bad give nothing. Derive reads one as a follow-up's Origin, with
// FollowUp set and FromPlan not (SPEC §5, Follow-ups).
func TestFollowUpOf(t *testing.T) {
	t.Parallel()
	marker := func(kind string, kv ...string) github.Marker {
		m := github.Marker{Kind: kind, Fields: map[string]string{}}
		for i := 0; i+1 < len(kv); i += 2 {
			m.Fields[kv[i]] = kv[i+1]
		}
		return m
	}
	if verify, run, item, ok := FollowUpOf(marker("origin", "verify", "#620", "run", "8f2c", "item", "F12")); !ok || verify != 620 || run != "8f2c" || item != "F12" {
		t.Errorf("FollowUpOf = %d, %q, %q, %t; want 620, 8f2c, F12", verify, run, item, ok)
	}
	for name, m := range map[string]github.Marker{
		"a plan's":      marker("origin", "plan", "#620", "rev", "1", "item", "T1"),
		"another kind":  marker("verify", "verify", "#620", "run", "r", "item", "F1"),
		"no verify":     marker("origin", "run", "r", "item", "F1"),
		"no #":          marker("origin", "verify", "620", "run", "r", "item", "F1"),
		"no number":     marker("origin", "verify", "#x", "run", "r", "item", "F1"),
		"zero":          marker("origin", "verify", "#0", "run", "r", "item", "F1"),
		"below zero":    marker("origin", "verify", "#-1", "run", "r", "item", "F1"),
		"no run":        marker("origin", "verify", "#620", "item", "F1"),
		"no item":       marker("origin", "verify", "#620", "run", "r"),
		"a plan's item": marker("origin", "verify", "#620", "run", "r", "item", "T1"),
		"item F":        marker("origin", "verify", "#620", "run", "r", "item", "F"),
		"item F0":       marker("origin", "verify", "#620", "run", "r", "item", "F0"),
		"item F01":      marker("origin", "verify", "#620", "run", "r", "item", "F01"),
		"item after":    marker("origin", "verify", "#620", "run", "r", "item", "F1x"),
		"item before":   marker("origin", "verify", "#620", "run", "r", "item", "xF1"),
	} {
		if verify, run, item, ok := FollowUpOf(m); ok || verify != 0 || run != "" || item != "" {
			t.Errorf("%s: FollowUpOf = %d, %q, %q, %t; want nothing", name, verify, run, item, ok)
		}
	}
	s := snap("A follow-up.\n\n<!-- issuedog:origin verify=#620 run=r item=F1 -->", nil)
	s.Author = appBot
	want := Origin{Verify: 620, Run: "r", Item: "F1", Comment: BodyID}
	if is := Derive(s, slug, clean); is.Origin != want || is.Item.FromPlan || !is.Item.FollowUp {
		t.Errorf("Derive gave Origin %+v, FromPlan %t, FollowUp %t; want %+v, a follow-up's alone", is.Origin, is.Item.FromPlan, is.Item.FollowUp, want)
	}
}

// Derive reads a follow-up's origin, verify=#N run=ID item=F<k>, where it
// reads a plan's (SPEC §5): from the App's clean body, or else from the
// newest clean App comment with a whole one, as the App's repost of a lost
// marker (SPEC §6.4). The body's marker wins while it's read, a plan's or
// a follow-up's, over a comment's of either. FollowUp follows it, and
// FromPlan stays false, so the plan order and a plan's children leave it
// alone. A marker in a
// person's issue or comment, in a dirty body or App comment, in a body
// someone else edited last, or one that isn't whole, gives none, so the
// issue is no follow-up. A follow-up's human=1 and check fields are
// ignored: it's never a human task. Any is true exactly when there's an
// origin, a plan's or a follow-up's.
func TestDeriveFollowUpOrigin(t *testing.T) {
	t.Parallel()
	const origin = "<!-- issuedog:origin verify=#736 run=run7 item=F2 -->"
	body := Origin{Verify: 736, Run: "run7", Item: "F2", Comment: BodyID}
	inComment := Origin{Verify: 736, Run: "run7", Item: "F2", Comment: 1}
	app := []github.Author{appBot}
	editedBy := func(by github.Author, bodyText string, authors []github.Author, comments ...string) *github.Snapshot {
		s := snap(bodyText, authors, comments...)
		s.BodyEdit = github.Edit{By: by, At: time.Unix(5, 0)}
		return s
	}
	byPerson := func(authors []github.Author, comments ...string) *github.Snapshot {
		s := snap("A follow-up, filed by a person.\n\n"+origin, authors, comments...)
		s.Author = owner
		return s
	}
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Origin
	}{
		{"the App's clean body", snap("Refuse it.\n\n"+origin, nil), clean, body},
		{"other fields, human=1 and a check among them", snap("<!-- issuedog:origin check=label human=1 item=F2 run=run7 value=x verify=#736 -->", nil), clean, body},
		{"a body the App edited last", editedBy(appBot, "Refuse it.\n\n"+origin, nil), clean, body},
		{"a clean App comment, the body edited by someone else", editedBy(owner, "Refuse it, edited.", app, "Reposted.\n\n"+origin), clean, inComment},
		{"a clean App comment, the body dirty", snap("Refuse it.", app, "Reposted.\n\n"+origin), dirtyIDs(BodyID), inComment},
		{"a body and a comment that are both read", snap("Refuse it.\n\n"+origin, app, "<!-- issuedog:origin verify=#736 run=run8 item=F5 -->"), clean, body},
		{"a comment after a plan's in the body", snap("Refuse it.\n\n<!-- issuedog:origin plan=#621 rev=1 item=T1 -->", app, origin), clean,
			Origin{Plan: 621, Rev: 1, Item: "T1", Comment: BodyID}},
		{"a body someone else edited last", editedBy(owner, "Refuse it.\n\n"+origin, nil), clean, Origin{}},
		{"a dirty body", snap("Refuse it.\n\n"+origin, nil), dirtyIDs(BodyID), Origin{}},
		{"a dirty App comment", editedBy(owner, "Refuse it, edited.", app, origin), dirtyIDs(1), Origin{}},
		{"a person's issue", byPerson(nil), clean, Origin{}},
		{"a person's issue with the marker in their comment", byPerson([]github.Author{owner}, origin), clean, Origin{}},
		{"an escaped marker", snap(github.Escape(origin), nil), clean, Origin{}},
		{"a marker that isn't whole", snap("<!-- issuedog:origin verify=#736 item=F2 -->", nil), clean, Origin{}},
	} {
		is := Derive(tt.s, slug, tt.dirty)
		if is.Origin != tt.want {
			t.Errorf("%s: origin = %+v, want %+v", tt.name, is.Origin, tt.want)
		}
		if is.Item.FollowUp != (tt.want.Verify != 0) || is.Item.FromPlan != (tt.want.Plan != 0) || is.Item.Human {
			t.Errorf("%s: FollowUp %t, FromPlan %t, Human %t; want %t, %t and no human task", tt.name,
				is.Item.FollowUp, is.Item.FromPlan, is.Item.Human, tt.want.Verify != 0, tt.want.Plan != 0)
		}
		if is.Origin.Any() != (tt.want != Origin{}) {
			t.Errorf("%s: Any = %t, want %t", tt.name, is.Origin.Any(), tt.want != Origin{})
		}
	}
	// OriginMarker and OriginOf read it as Derive does, for a repost of a
	// lost marker (SPEC §6.4).
	m, ok := OriginMarker("Refuse it.\n\n" + origin)
	if o, whole := OriginOf(m); !ok || !whole || o != body {
		t.Errorf("OriginMarker, OriginOf = %+v, %t, %+v, %t; want the follow-up's marker and %+v", m, ok, o, whole, body)
	}
	if plan := (Origin{Plan: 9, Rev: 1, Item: "T1"}); !plan.Any() {
		t.Errorf("Any of %+v = false, want true", plan)
	}
}

// failureTip and failureMain are full SHAs, a story branch's failing tip
// and the main commit that didn't merge into it.
const (
	failureTip  = "4b1d0e2c9a8f7e6d5c4b3a291807f6e5d4c3b2a1"
	failureMain = "5d55321d1accd2292e6164a847f21631e4016740"
)

// FailureOf reads the origin marker of an issue filed for a failure on a
// story branch (SPEC §5, Story branch failures): the story, the failing
// tip, a full SHA, SHA-1 or SHA-256, and a conflict bug's main commit, a
// full SHA too, with human=1 or other fields beside them. A plan's or a
// follow-up's origin, another kind of marker, and a story or a tip that's
// missing or bad give nothing, as does a main= that isn't a full SHA.
func TestFailureOf(t *testing.T) {
	t.Parallel()
	marker := func(kind string, kv ...string) github.Marker {
		m := github.Marker{Kind: kind, Fields: map[string]string{}}
		for i := 0; i+1 < len(kv); i += 2 {
			m.Fields[kv[i]] = kv[i+1]
		}
		return m
	}
	sha256 := failureTip + "0123456789abcdef0123456789abcdef01234567"[:24]
	for _, tt := range []struct {
		name      string
		m         github.Marker
		story     int
		tip, main string
	}{
		{"a bug's", marker("origin", "story", "#625", "tip", failureTip), 625, failureTip, ""},
		{"a human task's", marker("origin", "story", "#625", "tip", failureTip, "human", "1"), 625, failureTip, ""},
		{"a conflict bug's", marker("origin", "story", "#625", "tip", failureTip, "main", failureMain), 625, failureTip, failureMain},
		{"other fields", marker("origin", "story", "#625", "tip", failureTip, "x", "y", "item", "T1"), 625, failureTip, ""},
		{"a SHA-256 tip and main", marker("origin", "story", "#625", "tip", sha256, "main", sha256), 625, sha256, sha256},
	} {
		story, tip, main, ok := FailureOf(tt.m)
		if !ok || story != tt.story || tip != tt.tip || main != tt.main {
			t.Errorf("%s: FailureOf = %d, %q, %q, %t; want %d, %q, %q", tt.name, story, tip, main, ok, tt.story, tt.tip, tt.main)
		}
	}
	for name, m := range map[string]github.Marker{
		"a plan's":           marker("origin", "plan", "#625", "rev", "1", "item", "T1"),
		"a follow-up's":      marker("origin", "verify", "#625", "run", "r", "item", "F1"),
		"another kind":       marker("revision", "story", "#625", "tip", failureTip),
		"no story":           marker("origin", "tip", failureTip),
		"no #":               marker("origin", "story", "625", "tip", failureTip),
		"no number":          marker("origin", "story", "#x", "tip", failureTip),
		"story 0":            marker("origin", "story", "#0", "tip", failureTip),
		"a story below zero": marker("origin", "story", "#-1", "tip", failureTip),
		"no tip":             marker("origin", "story", "#625"),
		"an empty tip":       marker("origin", "story", "#625", "tip", ""),
		"a short tip":        marker("origin", "story", "#625", "tip", failureTip[:7]),
		"a tip one short":    marker("origin", "story", "#625", "tip", failureTip[:39]),
		"a tip one over":     marker("origin", "story", "#625", "tip", failureTip+"a"),
		"a tip in capitals":  marker("origin", "story", "#625", "tip", strings.ToUpper(failureTip)),
		"a tip that's a ref": marker("origin", "story", "#625", "tip", "main"),
		"a short main":       marker("origin", "story", "#625", "tip", failureTip, "main", failureMain[:7]),
		"an empty main":      marker("origin", "story", "#625", "tip", failureTip, "main", ""),
	} {
		if story, tip, main, ok := FailureOf(m); ok || story != 0 || tip != "" || main != "" {
			t.Errorf("%s: FailureOf = %d, %q, %q, %t; want nothing", name, story, tip, main, ok)
		}
	}
}

// Derive reads a story branch failure's origin, story=#N tip=<SHA>, where
// it reads a plan's (SPEC §5): from the App's clean body, or else from the
// newest clean App comment with a whole one, as the App's repost of a lost
// marker after someone made the body dirty (SPEC §6.4). Each field is
// read: Story and Tip, Main on a conflict bug, and Human on a human task,
// whose check is the tip check, of its tip, whatever check fields it has.
// A bug's check fields give no check. FromFailure follows the origin, with
// FromPlan and FollowUp false, and Any counts it. A marker in a person's
// issue or comment, in a dirty body or App comment, in a body someone else
// edited last, an escaped one, or one that isn't whole, as a partial one
// or one with a short SHA, gives none.
func TestDeriveFailureOrigin(t *testing.T) {
	t.Parallel()
	bug := "<!-- issuedog:origin story=#625 tip=" + failureTip + " -->"
	human := "<!-- issuedog:origin human=1 story=#625 tip=" + failureTip + " -->"
	conflict := "<!-- issuedog:origin main=" + failureMain + " story=#625 tip=" + failureTip + " -->"
	tipCheck := Check{Kind: CheckTip, Value: failureTip}
	body := Origin{Story: 625, Tip: failureTip, Comment: BodyID}
	in := func(o Origin, id int64) Origin { o.Comment = id; return o }
	app := []github.Author{appBot}
	editedBy := func(by github.Author, bodyText string, authors []github.Author, comments ...string) *github.Snapshot {
		s := snap(bodyText, authors, comments...)
		s.BodyEdit = github.Edit{By: by, At: time.Unix(5, 0)}
		return s
	}
	byPerson := func(authors []github.Author, comments ...string) *github.Snapshot {
		s := snap("A bug, filed by a person.\n\n"+bug, authors, comments...)
		s.Author = owner
		return s
	}
	for _, tt := range []struct {
		name  string
		s     *github.Snapshot
		dirty func(int64) bool
		want  Origin
	}{
		{"a bug's in the App's clean body", snap("Rule 3 failed.\n\n"+bug, nil), clean, body},
		{"a human task's", snap("Revert it.\n\n"+human, nil), clean, Origin{Story: 625, Tip: failureTip, Comment: BodyID, Human: true, Check: tipCheck}},
		{"a conflict bug's", snap("Merge it.\n\n"+conflict, nil), clean, Origin{Story: 625, Tip: failureTip, Main: failureMain, Comment: BodyID}},
		{"a human task's check fields", snap("<!-- issuedog:origin check=label human=1 story=#625 tip="+failureTip+" value=x -->", nil), clean,
			Origin{Story: 625, Tip: failureTip, Comment: BodyID, Human: true, Check: tipCheck}},
		{"a human task's unreadable check fields", snap("<!-- issuedog:origin check=nope human=1 story=#625 tip="+failureTip+" -->", nil), clean,
			Origin{Story: 625, Tip: failureTip, Comment: BodyID, Human: true, Check: tipCheck}},
		{"a bug's check fields", snap("<!-- issuedog:origin check=label story=#625 tip="+failureTip+" value=x -->", nil), clean, body},
		{"human=0", snap("<!-- issuedog:origin human=0 story=#625 tip="+failureTip+" -->", nil), clean, body},
		{"a body the App edited last", editedBy(appBot, "Rule 3 failed.\n\n"+bug, nil), clean, body},
		{"a repost after a dirty body", snap("Rule 3 failed.\n\n"+bug, app, "Reposted.\n\n"+human), dirtyIDs(BodyID),
			Origin{Story: 625, Tip: failureTip, Comment: 1, Human: true, Check: tipCheck}},
		{"a repost after someone else's edit", editedBy(owner, "Rule 3 failed, edited.", app, "Reposted.\n\n"+bug), clean, in(body, 1)},
		{"a body and a comment that are both read", snap("Rule 3 failed.\n\n"+bug, app, conflict), clean, body},
		{"a plan's in the body and a failure's in a comment", snap("<!-- issuedog:origin plan=#621 rev=1 item=T1 -->", app, bug), clean,
			Origin{Plan: 621, Rev: 1, Item: "T1", Comment: BodyID}},
		{"a body someone else edited last", editedBy(owner, "Rule 3 failed.\n\n"+bug, nil), clean, Origin{}},
		{"a dirty body", snap("Rule 3 failed.\n\n"+bug, nil), dirtyIDs(BodyID), Origin{}},
		{"a dirty App comment", editedBy(owner, "Rule 3 failed, edited.", app, bug), dirtyIDs(1), Origin{}},
		{"a person's issue", byPerson(nil), clean, Origin{}},
		{"a person's issue with the marker in their comment", byPerson([]github.Author{owner}, bug), clean, Origin{}},
		{"an untrusted user's comment", editedBy(owner, "Rule 3 failed, edited.", []github.Author{mallory}, bug), clean, Origin{}},
		{"an escaped marker", snap(github.Escape(bug), nil), clean, Origin{}},
		{"a marker with no tip", snap("<!-- issuedog:origin human=1 story=#625 -->", nil), clean, Origin{}},
		{"a marker with no story", snap("<!-- issuedog:origin human=1 tip="+failureTip+" -->", nil), clean, Origin{}},
		{"a short tip", snap("<!-- issuedog:origin story=#625 tip="+failureTip[:12]+" -->", nil), clean, Origin{}},
		{"a short main", snap("<!-- issuedog:origin main="+failureMain[:12]+" story=#625 tip="+failureTip+" -->", nil), clean, Origin{}},
	} {
		is := Derive(tt.s, slug, tt.dirty)
		if is.Origin != tt.want {
			t.Errorf("%s: origin = %+v, want %+v", tt.name, is.Origin, tt.want)
		}
		if is.Item.FromFailure != (tt.want.Story != 0) || is.Item.FromPlan != (tt.want.Plan != 0) || is.Item.FollowUp || is.Item.Human != tt.want.Human {
			t.Errorf("%s: FromFailure %t, FromPlan %t, FollowUp %t, Human %t; want %t, %t, false, %t", tt.name,
				is.Item.FromFailure, is.Item.FromPlan, is.Item.FollowUp, is.Item.Human, tt.want.Story != 0, tt.want.Plan != 0, tt.want.Human)
		}
		if is.Origin.Any() != (tt.want != Origin{}) {
			t.Errorf("%s: Any = %t, want %t", tt.name, is.Origin.Any(), tt.want != Origin{})
		}
	}
	// OriginMarker and OriginOf read it as Derive does, for a repost of a
	// lost marker (SPEC §6.4), every field kept as written.
	m, ok := OriginMarker("Merge it.\n\n" + conflict)
	if o, whole := OriginOf(m); !ok || !whole || o != (Origin{Story: 625, Tip: failureTip, Main: failureMain, Comment: BodyID}) {
		t.Errorf("OriginMarker, OriginOf = %+v, %t, %+v, %t; want the conflict bug's marker", m, ok, o, whole)
	}
	if f, err := github.FormatMarker(m); err != nil || f != conflict {
		t.Errorf("the marker formats as %s, %v; want %s", f, err, conflict)
	}
	if failure := (Origin{Story: 625, Tip: failureTip}); !failure.Any() {
		t.Errorf("Any of %+v = false, want true", failure)
	}
}

// EvidenceOf reads a refuted observation's bug's origin, evidence=<key>,
// and the spec task's, evidence=spec keys=<key>,<key> (SPEC §5, §16), and
// nothing else. Derive reads it into Origin's Evidence and Keys, as it
// reads a failure's, and FromEvidence and Any follow it.
func TestEvidenceOf(t *testing.T) {
	t.Parallel()
	marker := func(kind string, kv ...string) github.Marker {
		m := github.Marker{Kind: kind, Fields: map[string]string{}}
		for i := 0; i+1 < len(kv); i += 2 {
			m.Fields[kv[i]] = kv[i+1]
		}
		return m
	}
	for _, tt := range []struct {
		name string
		m    github.Marker
		key  string
		keys []string
	}{
		{"a bug's", marker("origin", "evidence", "squash-tree"), "squash-tree", nil},
		{"the spec task's", marker("origin", "evidence", "spec", "keys", "squash-tree,lease-push-ff"), "spec", []string{"squash-tree", "lease-push-ff"}},
		{"one key", marker("origin", "evidence", "spec", "keys", "squash-tree"), "spec", []string{"squash-tree"}},
	} {
		key, keys, ok := EvidenceOf(tt.m)
		if !ok || key != tt.key || !slices.Equal(keys, tt.keys) {
			t.Errorf("%s: EvidenceOf = %q, %q, %t; want %q, %q", tt.name, key, keys, ok, tt.key, tt.keys)
		}
	}
	for name, m := range map[string]github.Marker{
		"a plan's":          marker("origin", "plan", "#625", "rev", "1", "item", "T1"),
		"a failure's":       marker("origin", "story", "#625", "tip", failureTip),
		"another kind":      marker("evidence", "evidence", "squash-tree"),
		"an empty key":      marker("origin", "evidence", ""),
		"a key in capitals": marker("origin", "evidence", "Squash-tree"),
		"a key with a #":    marker("origin", "evidence", "#1"),
		"an empty key list": marker("origin", "evidence", "spec", "keys", ""),
		"a bad key listed":  marker("origin", "evidence", "spec", "keys", "squash-tree,,x"),
	} {
		if key, keys, ok := EvidenceOf(m); ok || key != "" || keys != nil {
			t.Errorf("%s: EvidenceOf = %q, %q, %t; want nothing", name, key, keys, ok)
		}
	}
	for _, tt := range []struct {
		name string
		s    *github.Snapshot
		want Origin
	}{
		{"a bug's", snap("Reconcile it.\n\n<!-- issuedog:origin evidence=squash-tree -->", nil), Origin{Evidence: "squash-tree"}},
		{"the spec task's", snap("Write them.\n\n<!-- issuedog:origin evidence=spec keys=squash-tree,lease-push-ff -->", nil),
			Origin{Evidence: "spec", Keys: "squash-tree,lease-push-ff"}},
		{"a person's", func() *github.Snapshot {
			s := snap("<!-- issuedog:origin evidence=squash-tree -->", nil)
			s.Author = owner
			return s
		}(), Origin{}},
	} {
		is := Derive(tt.s, slug, clean)
		if is.Origin != tt.want || is.Item.FromEvidence != (tt.want.Evidence != "") || is.Origin.Any() != (tt.want != Origin{}) || is.Item.FromFailure {
			t.Errorf("%s: origin %+v, FromEvidence %t, Any %t; want %+v", tt.name, is.Origin, is.Item.FromEvidence, is.Origin.Any(), tt.want)
		}
	}
}
