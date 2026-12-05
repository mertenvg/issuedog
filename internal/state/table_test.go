package state

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
)

func TestLookupFindsEveryRow(t *testing.T) {
	// One case per §7.2 row, in SPEC order. Keep in sync with SPEC.md.
	cases := []struct {
		from, to Stage
		class    Class
		trigger  Trigger
	}{
		{Intake, Clarifying, ClassUntyped, TriggerTrusted},
		{Intake, Planning, ClassStory, TriggerCreated},
		{Intake, Ready, ClassTask, TriggerCreated},
		{Intake, Ready, ClassTask, TriggerFollowUpApproved},
		{Intake, NeedsHuman, ClassHumanTask, TriggerCreated},
		{Intake, Ready, ClassBug, TriggerCreated},
		{Clarifying, Clarifying, ClassBug, TriggerMoreQuestions},
		{Clarifying, Clarifying, ClassUntyped, TriggerRoundAnswered},
		{Clarifying, SpecReview, ClassOwnerStory, TriggerSpecWritten},
		{Clarifying, Ready, ClassNewOwnerTask, TriggerTaskWritten},
		{Clarifying, Ready, ClassTask, TriggerAnswered},
		{Clarifying, SpecReview, ClassUntyped, TriggerSettingsDrafted},
		{Clarifying, Closed, ClassSettings, TriggerSettingsRefused},
		{SpecReview, Clarifying, ClassEpic, TriggerSpecRevise},
		{SpecReview, Planning, ClassEpic, TriggerSpecApproved},
		{SpecReview, Clarifying, ClassSettings, TriggerSettingsInvalid},
		{SpecReview, Closed, ClassSettings, TriggerSettingsApplied},
		{Planning, Planning, ClassOwnerStory, TriggerPlanQuestions},
		{Planning, Planning, ClassStory, TriggerRoundAnswered},
		{Planning, PlanReview, ClassStory, TriggerPlanValid},
		{Planning, Planned, ClassStory, TriggerPlanNoReview},
		{PlanReview, Planning, ClassEpic, TriggerPlanRevise},
		{PlanReview, Planned, ClassOwnerStory, TriggerPlanApproved},
		{InProgress, Ready, ClassTask, TriggerParentChangedTask},
		{Held, NeedsHuman, ClassHumanTask, TriggerParentChangedHumanTask},
		{Planned, Planning, ClassStory, TriggerParentChangedStory},
		{PROpen, Held, ClassTask, TriggerDropped},
		{Planned, Closed, ClassStory, TriggerStoryVerified},
		{Planned, Closed, ClassEpic, TriggerChildrenClosed},
		{Ready, InProgress, ClassBug, TriggerScheduled},
		{InProgress, Clarifying, ClassTask, TriggerImplementerQuestion},
		{InProgress, Verifying, ClassTask, TriggerImplemented},
		{InProgress, NeedsHuman, ClassOwnerTask, TriggerImplementerBlocked},
		{InProgress, NeedsHuman, ClassBug, TriggerAttemptCap},
		{Verifying, InProgress, ClassTask, TriggerFindings},
		{Verifying, NeedsHuman, ClassTask, TriggerAttemptCap},
		{Verifying, Clarifying, ClassTask, TriggerVerifierQuestion},
		{Verifying, PROpen, ClassBug, TriggerVerified},
		{Verifying, PROpen, ClassTask, TriggerPersonPushed},
		{Verifying, Closed, ClassBug, TriggerNothingToMerge},
		{PROpen, InProgress, ClassTask, TriggerReviewChanges},
		{PROpen, Verifying, ClassTask, TriggerNewHead},
		{PROpen, PROpen, ClassTask, TriggerMainMoved},
		{PROpen, Closed, ClassBug, TriggerMerged},
		{NeedsHuman, Closed, ClassTask, TriggerMerged},
		{PROpen, NeedsHuman, ClassTask, TriggerPRClosed},
		{PROpen, NeedsHuman, ClassBug, TriggerUntrustedMerge},
		{InProgress, NeedsHuman, ClassOwnerTask, TriggerUntrustedMerge},
		{Verifying, NeedsHuman, ClassTask, TriggerUntrustedMerge},
		{NeedsHuman, NeedsHuman, ClassTask, TriggerUntrustedMerge},
		{NeedsHuman, PROpen, ClassBug, TriggerPRReopened},
		{NeedsHuman, Ready, ClassTask, TriggerHandoffDone},
		{NeedsHuman, Closed, ClassHumanTask, TriggerHumanTaskDone},
		{SpecReview, Held, ClassEpic, TriggerHold},
		{Intake, Held, ClassUntyped, TriggerDiscussionHold},
		{Held, Clarifying, ClassStory, TriggerDiscussionResolved},
		{Clarifying, SpecReview, ClassEpic, TriggerDiscussionNoChange},
		{Clarifying, SpecReview, ClassOwnerStory, TriggerSpecRewritten},
		{Clarifying, Planning, ClassStory, TriggerPlanChanged},
		{Clarifying, Ready, ClassBug, TriggerTaskRewritten},
		{Clarifying, NeedsHuman, ClassHumanTask, TriggerHumanTaskRewritten},
		{Held, InProgress, ClassTask, TriggerResume},
		{Held, Clarifying, ClassEpic, TriggerResumeAfterDiscussion},
		{Held, Closed, ClassHumanTask, TriggerClosed},
		{PROpen, Closed, ClassBug, TriggerConflictMoot},
		{Closed, Held, ClassTask, TriggerReopened},
	}
	if len(cases) != len(table) {
		t.Fatalf("%d cases for %d table rows", len(cases), len(table))
	}
	// A row is its from, to, classes and trigger: the created rows share a
	// trigger.
	found := map[Row]bool{}
	for _, c := range cases {
		r, err := Lookup(c.from, c.to, c.class, c.trigger)
		if err != nil {
			t.Errorf("Lookup(%s, %s, %s, %s): %v", c.from, c.to, c.class, c.trigger, err)
			continue
		}
		found[r] = true
	}
	if len(found) != len(table) {
		t.Errorf("found %d distinct rows of %d", len(found), len(table))
	}
}

func TestLookupMissing(t *testing.T) {
	for _, c := range []struct {
		name     string
		from, to Stage
		class    Class
		trigger  Trigger
	}{
		{"story with a parent approved", SpecReview, Planning, ClassStory, TriggerSpecApproved},
		{"task gets a spec", Clarifying, SpecReview, ClassTask, TriggerSpecWritten},
		{"owner task gets a spec", Clarifying, SpecReview, ClassOwnerTask, TriggerSpecWritten},
		{"bug before ready answers a task question", Clarifying, Ready, ClassNewBug, TriggerAnswered},
		{"owner task before ready answers a task question", Clarifying, Ready, ClassNewOwnerTask, TriggerAnswered},
		{"bug after ready is rewritten as a new one", Clarifying, Ready, ClassBug, TriggerTaskWritten},
		{"untyped issue leaves clarifying through origin", Clarifying, PROpen, ClassUntyped, TriggerDiscussionNoChange},
		{"untyped issue resumes past clarifying", Held, Ready, ClassUntyped, TriggerResume},
		{"intake to planning", Intake, Planning, ClassEpic, TriggerTrusted},
		{"wrong trigger", Verifying, PROpen, ClassTask, TriggerFindings},
		{"bug approved", SpecReview, Planning, ClassBug, TriggerSpecApproved},
		{"untyped leaves clarifying", Clarifying, Ready, ClassUntyped, TriggerTaskWritten},
		{"human task scheduled", Ready, InProgress, ClassHumanTask, TriggerScheduled},
		{"blocked task closed by /done", NeedsHuman, Closed, ClassTask, TriggerHumanTaskDone},
		{"human task closed by a merge", NeedsHuman, Closed, ClassHumanTask, TriggerMerged},
		{"untrusted merge at ready", Ready, NeedsHuman, ClassTask, TriggerUntrustedMerge},
		{"untrusted merge closes", PROpen, Closed, ClassTask, TriggerUntrustedMerge},
		{"merge closes at in-progress by the merged row", InProgress, Closed, ClassTask, TriggerMerged},
		{"resume to held", Held, Held, ClassTask, TriggerResume},
		{"placeholder as input", Held, PreviousAt, ClassTask, TriggerResume},
		{"closed is not open", Closed, Held, ClassTask, TriggerHold},
		{"nothing to merge hands off no more", Verifying, NeedsHuman, ClassTask, TriggerNothingToMerge},
	} {
		if _, err := Lookup(c.from, c.to, c.class, c.trigger); !errors.Is(err, ErrNoTransition) {
			t.Errorf("%s: got %v, want ErrNoTransition", c.name, err)
		}
	}
}

// TestLookupPlanQuestions: the planner's question round, planning →
// planning, is for an epic and a story with or without a parent, and for
// no task, bug or untyped issue (#253). It's only a planner round's: the
// interviewer's trigger doesn't move planning to planning, and the
// planner's doesn't move clarifying to clarifying.
func TestLookupPlanQuestions(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		class Class
		ok    bool
	}{
		{"epic", ClassEpic, true},
		{"story with a parent", ClassStory, true},
		{"story with no parent", ClassOwnerStory, true},
		{"task", ClassTask, false},
		{"owner task", ClassOwnerTask, false},
		{"human task", ClassHumanTask, false},
		{"bug", ClassBug, false},
		{"new bug", ClassNewBug, false},
		{"new owner task", ClassNewOwnerTask, false},
		{"untyped", ClassUntyped, false},
	} {
		r, err := Lookup(Planning, Planning, c.class, TriggerPlanQuestions)
		switch {
		case c.ok && err != nil:
			t.Errorf("%s: Lookup = %v, want the row", c.name, err)
		case c.ok && (r.From() != Planning || r.To() != Planning || r.Trigger() != TriggerPlanQuestions):
			t.Errorf("%s: Lookup = %s → %s on %s, want planning → planning on %s", c.name, r.From(), r.To(), r.Trigger(), TriggerPlanQuestions)
		case !c.ok && !errors.Is(err, ErrNoTransition):
			t.Errorf("%s: Lookup = %v, want ErrNoTransition", c.name, err)
		}
	}
	if _, err := Lookup(Planning, Planning, ClassEpic, TriggerMoreQuestions); !errors.Is(err, ErrNoTransition) {
		t.Errorf("more-questions at planning: got %v, want ErrNoTransition", err)
	}
	if _, err := Lookup(Clarifying, Clarifying, ClassEpic, TriggerPlanQuestions); !errors.Is(err, ErrNoTransition) {
		t.Errorf("plan-questions at clarifying: got %v, want ErrNoTransition", err)
	}
}

// TestLookupCreated: a created child's first move (SPEC §7.2) is
// intake → planning for a story with a parent, intake → ready for a task
// from a plan, and intake → needs-human for a human task, each only for
// its class, and a bug filed for a failure on a story branch, which is a
// ClassBug from intake, enters by intake → ready (SPEC §7.5). An owner's
// story or task, an epic, a bug before ready and an untyped issue get none
// of them, nor does a class get another's first stage.
func TestLookupCreated(t *testing.T) {
	t.Parallel()
	first := map[Class]Stage{ClassStory: Planning, ClassTask: Ready, ClassHumanTask: NeedsHuman, ClassBug: Ready}
	classes := []Class{ClassEpic, ClassStory, ClassOwnerStory, ClassTask, ClassOwnerTask, ClassHumanTask,
		ClassBug, ClassUntyped, ClassNewBug, ClassNewOwnerTask, ClassSettings}
	if len(classes) != len(classNames) {
		t.Fatalf("%d classes for %d class names", len(classes), len(classNames))
	}
	for _, c := range classes {
		for _, to := range append(slices.Clone(openStages), Closed) {
			r, err := Lookup(Intake, to, c, TriggerCreated)
			want, ok := first[c]
			switch {
			case ok && to == want && err != nil:
				t.Errorf("%s: Lookup(intake, %s) = %v, want the created row", c, to, err)
			case ok && to == want && (r.From() != Intake || r.To() != want || r.Trigger() != TriggerCreated || r.Classes() != c):
				t.Errorf("%s: Lookup(intake, %s) = %s → %s for %s on %s, want the created row for %s alone", c, to, r.From(), r.To(), r.Classes(), r.Trigger(), c)
			case (!ok || to != want) && !errors.Is(err, ErrNoTransition):
				t.Errorf("%s: Lookup(intake, %s) = %v, want ErrNoTransition", c, to, err)
			}
		}
		// The first move is only from intake.
		if want, ok := first[c]; ok {
			if _, err := Lookup(Clarifying, want, c, TriggerCreated); !errors.Is(err, ErrNoTransition) {
				t.Errorf("%s: Lookup(clarifying, %s) = %v, want ErrNoTransition", c, want, err)
			}
		}
	}
	// No other trigger moves a child out of intake to its first stage.
	for c, to := range first {
		if _, err := Lookup(Intake, to, c, TriggerTrusted); !errors.Is(err, ErrNoTransition) {
			t.Errorf("%s: trusted to %s = %v, want ErrNoTransition", c, to, err)
		}
	}
}

// TestLookupFollowUpApproved: a follow-up's approval (SPEC §7.2, §10.2) is
// its first move, intake → ready, for a task the daemon filed alone, and
// from intake alone. No other class gets it, the owner's tasks and bugs
// included, nor does it move a task to any other stage.
func TestLookupFollowUpApproved(t *testing.T) {
	t.Parallel()
	for c := Class(1); c&All != 0; c <<= 1 {
		for _, from := range append(slices.Clone(openStages), Closed) {
			for _, to := range append(slices.Clone(openStages), Closed) {
				r, err := Lookup(from, to, c, TriggerFollowUpApproved)
				want := c == ClassTask && from == Intake && to == Ready
				switch {
				case want && (err != nil || r.Classes() != ClassTask || r.Trigger() != TriggerFollowUpApproved):
					t.Errorf("%s: Lookup(%s, %s) = %+v, %v; want the follow-up's approval for a task alone", c, from, to, r, err)
				case !want && !errors.Is(err, ErrNoTransition):
					t.Errorf("%s: Lookup(%s, %s) = %v, want ErrNoTransition", c, from, to, err)
				}
			}
		}
	}
}

// TestLookupConflictMoot: the App's close of a moot conflict bug (SPEC
// §7.2, §7.5) moves a bug from any open stage, held included, to closed,
// and nowhere else. No other class gets it, a bug before ready among them,
// as a failure's bug is a ClassBug from intake, and nothing moves from
// closed on it.
func TestLookupConflictMoot(t *testing.T) {
	t.Parallel()
	for c := Class(1); c&All != 0; c <<= 1 {
		for _, from := range append(slices.Clone(openStages), Closed) {
			for _, to := range append(slices.Clone(openStages), Closed) {
				r, err := Lookup(from, to, c, TriggerConflictMoot)
				want := c == ClassBug && from != Closed && to == Closed
				switch {
				case want && (err != nil || r.From() != AnyOpen || r.Classes() != ClassBug || r.Trigger() != TriggerConflictMoot):
					t.Errorf("%s: Lookup(%s, %s) = %+v, %v; want the moot close for a bug alone", c, from, to, r, err)
				case !want && !errors.Is(err, ErrNoTransition):
					t.Errorf("%s: Lookup(%s, %s) = %v, want ErrNoTransition", c, from, to, err)
				}
			}
		}
	}
}

func TestLookupNeedsOneClass(t *testing.T) {
	for _, c := range []Class{0, AnyTask, 1 << 12} {
		_, err := Lookup(Intake, Clarifying, c, TriggerTrusted)
		if err == nil || errors.Is(err, ErrNoTransition) {
			t.Errorf("class %s: got %v, want a class error", c, err)
		}
	}
}

// TestTableMatchesSpec checks the table against SPEC.md row for row. A row's
// classes may be narrower than its "Applies to" column, never wider.
func TestTableMatchesSpec(t *testing.T) {
	raw, err := os.ReadFile("../../SPEC.md")
	if err != nil {
		t.Fatalf("read SPEC: %v", err)
	}
	applies := map[string]Class{
		"all":                               All,
		"epic, or story with no parent":     epicOrOwnerStory,
		"bug, or task filed by the owner":   NewBugOrOwnerTask | ClassBug | ClassOwnerTask,
		"epic, story":                       ClassEpic | AnyStory,
		"story":                             AnyStory,
		"story, or epic planned into tasks": ClassEpic | AnyStory,
		"epic planned into stories":         ClassEpic,
		"task":                              AnyTask | ClassHumanTask,
		"task, bug":                         AnyTask | ClassHumanTask | NewBugOrOwnerTask,
		"bug":                               ClassBug | ClassNewBug,
		"settings request":                  ClassSettings,
		"epic, story with no parent, or settings request":          epicOrOwnerStory | ClassSettings,
		"settings request, untyped, epic, or story with no parent": settingsOrNew,
	}
	stage := func(s string) Stage {
		switch s {
		case "any open":
			return AnyOpen
		case "previous (`at`)":
			return PreviousAt
		case "previous (`origin`)":
			return PreviousOrigin
		}
		if st := Stage(s); st.Open() || st == Closed {
			return st
		}
		t.Fatalf("SPEC §7.2: unknown stage %q", s)
		return ""
	}
	_, section, _ := strings.Cut(string(raw), "### 7.2 Transitions")
	section, _, _ = strings.Cut(section, "### 7.3")
	// The table runs from its header to the first blank line. Every line in
	// it is a row, with or without outer pipes, so none can be skipped.
	lines := strings.Split(section, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "| From |") })
	if start < 0 {
		t.Fatal("SPEC §7.2: no table header")
	}
	var n int
	for i := start; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "|") {
			line = "|" + line
		}
		if !strings.HasSuffix(line, "|") || strings.HasSuffix(line, `\|`) {
			line += "|"
		}
		// Split on unescaped pipes only, and fail on any line that isn't a
		// 4-column row.
		cols := strings.Split(strings.ReplaceAll(line, `\|`, "\x00"), "|")
		if len(cols) != 6 {
			t.Fatalf("SPEC §7.2 line %d doesn't parse as a 4-column row: %q", i, lines[i])
		}
		if strings.TrimSpace(cols[1]) == "From" || strings.HasPrefix(strings.TrimSpace(cols[1]), "---") {
			continue
		}
		if n >= len(table) {
			t.Fatalf("SPEC §7.2 has more than the table's %d rows", len(table))
		}
		r := table[n]
		n++
		want, ok := applies[strings.TrimSpace(cols[3])]
		if !ok {
			t.Errorf("SPEC §7.2 row %d: unknown Applies to %q", n, cols[3])
		}
		from, to := stage(strings.TrimSpace(cols[1])), stage(strings.TrimSpace(cols[2]))
		if r.From() != from || r.To() != to || r.Classes() == 0 || r.Classes()&^want != 0 {
			t.Errorf("row %d: table has %s → %s for %s, SPEC has %s → %s for %s", n, r.From(), r.To(), r.Classes(), from, to, want)
		}
	}
	if n != len(table) {
		t.Errorf("SPEC §7.2 has %d rows, the table %d", n, len(table))
	}
}

// fitsItems is an item of each class, by the class's name, and one of a
// type the pipeline doesn't know.
var fitsItems = map[string]Item{
	"epic":           {Type: "epic"},
	"story":          {Type: "story", HasParent: true},
	"owner-story":    {Type: "story"},
	"task":           {Type: "task", FromPlan: true},
	"owner-task":     {Type: "task", ReachedReady: true},
	"human-task":     {Type: "task", FromPlan: true, Human: true},
	"bug":            {Type: "bug", ReachedReady: true},
	"untyped":        {},
	"new-bug":        {Type: "bug"},
	"new-owner-task": {Type: "task"},
	"settings":       {Type: "task", Settings: true},
	"feature":        {Type: "feature"},
}

// Fits, in the cases SPEC §4 and §7.2 give and a few more.
func TestFits(t *testing.T) {
	for _, tt := range []struct {
		name string
		s    Stage
		item Item
		want bool
	}{
		{"an epic at ready", Ready, fitsItems["epic"], false},
		{"a task at spec-review", SpecReview, fitsItems["task"], false},
		{"an owner's task at spec-review", SpecReview, fitsItems["new-owner-task"], false},
		{"an untyped issue at spec-review", SpecReview, fitsItems["untyped"], false},
		{"a settings request with no type at spec-review", SpecReview, Item{Settings: true}, true},
		{"a settings request at planning", Planning, fitsItems["settings"], false},
		{"a story with a parent at spec-review", SpecReview, fitsItems["story"], false},
		{"an owner's story at planning", Planning, fitsItems["owner-story"], true},
		{"an epic at spec-review, its type in capitals", SpecReview, Item{Type: "Epic"}, true},
		{"a task at in-progress", InProgress, fitsItems["task"], true},
		{"a new bug at ready", Ready, fitsItems["new-bug"], true},
		{"a new bug at in-progress", InProgress, fitsItems["new-bug"], false},
		{"a human task at in-progress", InProgress, fitsItems["human-task"], false},
		{"an untyped issue at planning", Planning, fitsItems["untyped"], false},
		{"an untyped issue at closed", Closed, fitsItems["untyped"], true},
		{"feature at closed", Closed, fitsItems["feature"], false},
		{"a placeholder from", AnyOpen, fitsItems["epic"], false},
		{"a placeholder to", PreviousAt, fitsItems["task"], false},
		{"a placeholder to, untyped", PreviousOrigin, fitsItems["untyped"], false},
		{"no stage", Stage("nowhere"), fitsItems["task"], false},
		{"an empty stage", Stage(""), fitsItems["untyped"], false},
	} {
		if got := Fits(tt.s, tt.item); got != tt.want {
			t.Errorf("%s: Fits(%s, %+v) = %v, want %v", tt.name, tt.s, tt.item, got, tt.want)
		}
	}
}

// Fits, for every class at every stage: intake, clarifying and held fit
// every type; other stages follow the §7.2 rows, other than those from "any
// open"; an unknown type fits only intake.
func TestFitsEveryClass(t *testing.T) {
	always := []Stage{Intake, Clarifying, Held}
	story := []Stage{Planning, PlanReview, Planned, Closed}
	task := []Stage{Ready, InProgress, Verifying, PROpen, NeedsHuman, Closed}
	want := map[string][]Stage{
		"epic":           append([]Stage{SpecReview}, story...),
		"story":          story,
		"owner-story":    append([]Stage{SpecReview}, story...),
		"task":           task,
		"owner-task":     task,
		"human-task":     {NeedsHuman, Closed},
		"bug":            task,
		"untyped":        {Closed},
		"new-bug":        {Ready, Closed},
		"new-owner-task": {Ready, Closed},
		"settings":       {SpecReview, Closed},
	}
	if len(want)+1 != len(fitsItems) {
		t.Fatalf("%d classes for %d items", len(want), len(fitsItems))
	}
	for name, it := range fitsItems {
		c, err := ClassOf(it)
		fits := slices.Concat(want[name], always)
		switch {
		case name == "feature" && !errors.Is(err, ErrUnknownType):
			t.Fatalf("ClassOf(%+v) = %s, %v; want an unknown type", it, c, err)
		case name == "feature":
			fits = []Stage{Intake}
		case err != nil || c.String() != name:
			t.Fatalf("ClassOf(%+v) = %s, %v; want %s", it, c, err, name)
		}
		for _, s := range append(slices.Clone(openStages), Closed) {
			if got := Fits(s, it); got != slices.Contains(fits, s) {
				t.Errorf("Fits(%s, %s) = %v, want %v", s, name, got, !got)
			}
		}
	}
}

// Leaving out the rows from "any open" leaves out no stage they lead to:
// another row, or the rule for held, has each of their classes there.
func TestFitsAnyOpenRowsAreCovered(t *testing.T) {
	var n int
	for _, r := range table {
		if r.From() != AnyOpen {
			continue
		}
		n++
		for name, it := range fitsItems {
			if c, err := ClassOf(it); err == nil && r.Classes()&c != 0 && !Fits(r.To(), it) {
				t.Errorf("%s → %s on %s: %s doesn't fit there", r.From(), r.To(), r.Trigger(), name)
			}
		}
	}
	if n != 8 {
		t.Errorf("%d rows from any open, want 8", n)
	}
}

// Fits's own rules hold whatever the table says: with no rows, intake,
// clarifying and held still fit every type and nothing else fits; and a
// row from "any open" adds no stage to its class.
func TestFitsRulesBesideTheTable(t *testing.T) {
	saved := table
	t.Cleanup(func() { table = saved })
	table = nil
	for name, it := range fitsItems {
		for _, s := range append(slices.Clone(openStages), Closed) {
			want := s == Intake || (name != "feature" && (s == Clarifying || s == Held))
			if got := Fits(s, it); got != want {
				t.Errorf("with no rows, Fits(%s, %s) = %v, want %v", s, name, got, want)
			}
		}
	}
	table = []Row{{AnyOpen, Ready, ClassEpic, TriggerHold}, {AnyOpen, Closed, All, TriggerClosed}}
	for _, s := range []Stage{Ready, Closed} {
		if Fits(s, fitsItems["epic"]) {
			t.Errorf("with only rows from any open, an epic fits %s", s)
		}
	}
}

// A plan task whose body someone else edited keeps its class when a clean
// App comment carries its origin (#290), so it still fits the task stages;
// with the comment dirty, it's an owner task. A human task's comment, with
// human=1, keeps ClassHumanTask, which fits needs-human and never
// in-progress.
func TestOriginInACommentKeepsTheClass(t *testing.T) {
	t.Parallel()
	const (
		task  = "<!-- issuedog:origin plan=#195 rev=1 item=T1 -->"
		human = "<!-- issuedog:origin plan=#195 rev=1 item=T9 human=1 -->"
		moved = "<!-- issuedog:transition from=planned to=ready event=p9 -->"
	)
	edited := func(origin string) *github.Snapshot {
		s := snap("The task, edited by the owner.", []github.Author{appBot, appBot}, origin, moved)
		s.Type, s.Parent = "task", 195
		s.BodyEdit = github.Edit{By: owner, At: time.Unix(5, 0)}
		return s
	}
	for _, tt := range []struct {
		name      string
		s         *github.Snapshot
		dirty     func(int64) bool
		want      Class
		fits, not Stage
	}{
		{"a plan task", edited(task), clean, ClassTask, InProgress, SpecReview},
		{"a human task", edited(human), clean, ClassHumanTask, NeedsHuman, InProgress},
		{"a plan task whose comment is dirty", edited(task), dirtyIDs(1), ClassOwnerTask, InProgress, Planning},
	} {
		it := Derive(tt.s, slug, tt.dirty).Item
		if c, err := ClassOf(it); err != nil || c != tt.want {
			t.Errorf("%s: class = %s, %v; want %s", tt.name, c, err, tt.want)
		}
		if !Fits(tt.fits, it) || Fits(tt.not, it) {
			t.Errorf("%s: fits %s = %v and %s = %v, want true and false", tt.name, tt.fits, Fits(tt.fits, it), tt.not, Fits(tt.not, it))
		}
	}
}

// The created rows change Fits for no stage and no class (#275): each
// class already fits its first stage through its other rows, and intake
// fits every class. Fits with and without them agrees everywhere.
func TestFitsUnchangedByCreatedRows(t *testing.T) {
	stages := append(slices.Clone(openStages), Closed)
	with := map[string]bool{}
	for name, it := range fitsItems {
		for _, s := range stages {
			with[name+" at "+string(s)] = Fits(s, it)
		}
	}
	saved := table
	t.Cleanup(func() { table = saved })
	table = slices.DeleteFunc(slices.Clone(saved), func(r Row) bool { return r.Trigger() == TriggerCreated })
	if len(table) != len(saved)-4 {
		t.Fatalf("%d created rows, want 4", len(saved)-len(table))
	}
	for name, it := range fitsItems {
		for _, s := range stages {
			if got, want := Fits(s, it), with[name+" at "+string(s)]; got != want {
				t.Errorf("Fits(%s, %s) = %v without the created rows, %v with them", s, name, got, want)
			}
		}
	}
}

// TestLookupSettings: a settings request moves clarifying → spec-review on
// its draft and clarifying → closed on a refusal, as an untyped issue, an
// epic or an owner's story may before the draft makes it one, and
// spec-review → clarifying on a send-back or an invalid draft, and
// spec-review → closed on an applied approval, as a settings request
// alone. No other class gets these moves, and nothing moves a settings
// request to planning but a hold's or a discussion's return to the stage
// it came from. The rows the other classes had stay as they were.
func TestLookupSettings(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		from, to Stage
		trigger  Trigger
		classes  Class
	}{
		{Clarifying, SpecReview, TriggerSettingsDrafted, settingsOrNew},
		{Clarifying, Closed, TriggerSettingsRefused, settingsOrNew},
		{SpecReview, Clarifying, TriggerSpecRevise, epicOrOwnerStory | ClassSettings},
		{SpecReview, Clarifying, TriggerSettingsInvalid, ClassSettings},
		{SpecReview, Closed, TriggerSettingsApplied, ClassSettings},
		{SpecReview, Planning, TriggerSpecApproved, epicOrOwnerStory},
		{Clarifying, SpecReview, TriggerSpecWritten, epicOrOwnerStory},
	} {
		for k := Class(1); k&All != 0; k <<= 1 {
			r, err := Lookup(c.from, c.to, k, c.trigger)
			switch want := c.classes&k != 0; {
			case want && (err != nil || r.From() != c.from || r.To() != c.to || r.Classes() != c.classes):
				t.Errorf("%s: Lookup(%s, %s, %s) = %+v, %v; want the row for %s", k, c.from, c.to, c.trigger, r, err, c.classes)
			case !want && !errors.Is(err, ErrNoTransition):
				t.Errorf("%s: Lookup(%s, %s, %s) = %v, want ErrNoTransition", k, c.from, c.to, c.trigger, err)
			}
		}
	}
	for _, r := range table {
		for _, from := range append(slices.Clone(openStages), Closed) {
			got, err := Lookup(from, Planning, ClassSettings, r.Trigger())
			if err == nil && got.To() != PreviousAt && got.To() != PreviousOrigin {
				t.Errorf("Lookup(%s, planning, settings, %s) = %s → %s, want no move to planning", from, r.Trigger(), got.From(), got.To())
			}
			if from == SpecReview && err == nil {
				t.Errorf("Lookup(spec-review, planning, settings, %s) = %+v, want ErrNoTransition", r.Trigger(), got)
			}
		}
	}
}
