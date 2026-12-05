package daemon

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// planFacts is what checkPlan checks a planner output against.
type planFacts struct {
	Issue int         // the issue planned
	Class state.Class // its class: an epic, or a story with or without a parent
	// Scopes is config's scopes, the only ones a task may have.
	Scopes   []string
	MaxTasks int // plan.max_tasks, a hard limit (SPEC §11.3)
	Models   config.Models
	// MaxQuestions is loop.max_questions_per_round, and Round the round
	// a question round is asked as.
	MaxQuestions int
	Round        int
	// SubIssues is the issue's sub-issues before the plan's are created.
	SubIssues int
	// Priority is the issue's priority, p0 to p3, which an item without
	// one of its own gets, or "" if the issue has none.
	Priority string
	Notify   []string // config's notify, for the cc line
	// Rev is the plan revision the plan is posted as, and NoReview is set
	// when the plan skips review (planView.NoReview): they change the
	// comment's text, which the length rule counts.
	Rev      int
	NoReview bool
	// Fields are the move's marker fields beside from, to, rev and run,
	// as Result.Move sets them: seen=, model=, effort= and ran=. They're
	// in the comment too, so the length rule counts them.
	Fields map[string]string
	// Prior is the approved plan and its children, read, when the plan is
	// a revision of an issue planned before, or nil for a first plan.
	Prior *planPrior
	// On a task re-planned at its attempt cap, what its body is rendered
	// with (replanBody): the header's parent (taskParent), the attempts of
	// the round its re-plan ended (replanAttempts), and the App's slug and
	// the day, YYYY-MM-DD, for its Decisions line.
	Parent   string
	Attempts int
	By, Date string
}

// replanBody is t, a re-planned task, as its issue body under f, without
// its origin marker: renderTask's, with f's parent and priority, then a
// Decisions heading holding one line, that the task was re-planned after
// the round's f.Attempts failed attempts, t's reason, and who decided,
// on which day (renderDecision), escaped.
func (f planFacts) replanBody(t planReplanTask) string {
	line := renderDecision(decision{By: f.By, Where: f.Date, Reason: t.Reason,
		Choice: fmt.Sprintf("Re-planned after the round's %d failed attempts", f.Attempts)})
	return renderTask(t.interviewTask, f.Parent, f.Priority) + "\n\n" + decisionsHeading + "\n\n- " + line
}

// view is the planView a plan is rendered with under f.
func (f planFacts) view() planView {
	v := planView{Issue: f.Issue, Rev: f.Rev, Priority: f.Priority, Notify: f.Notify, NoReview: f.NoReview,
		MaxTasks: f.MaxTasks, SubIssues: f.SubIssues}
	if f.Prior != nil {
		v.Revised, v.Earlier = true, f.Prior.Items
		for _, c := range f.Prior.Children {
			if c.Closed {
				v.Closed = append(v.Closed, c.Item)
			}
		}
	}
	return v
}

// The rules checkPlan enforces beside the interviewer's question rules,
// ruleOutcome, ruleOneLine and ruleLength. Each failure names one.
const (
	ruleStructure = "structure"
	ruleItemID    = "item-id"
	ruleScope     = "scope"
	ruleMaxTasks  = "max-tasks"
	ruleDependsOn = "depends-on"
	ruleCycle     = "cycle"
	ruleSubIssues = "sub-issues"
	ruleLinks     = "links"
	ruleModel     = "model"
	ruleEffort    = "effort"
	rulePriority  = "priority"
	ruleHumanTask = "human-task"
	ruleHumanKind = "human-kind"
	ruleHumanGoal = "human-goal"
	ruleDoneWhen  = "done-when"
	ruleFilePaths = "file-paths"
)

// planItemIDRE is a plan item's ID: S<n> for a story, T<n> for a task.
var planItemIDRE = regexp.MustCompile(`^[ST][1-9][0-9]*$`)

// planPriorities are the priorities an item may have.
var planPriorities = []string{"p0", "p1", "p2", "p3"}

// planLengthRunID stands in for the run's ID in the transition marker the
// length rule counts. It's as long as a run's ID (Runs.newID).
const planLengthRunID = "00000000"

// checkPlan checks out against f after the schema, which it doesn't
// trust: the daemon fails closed, so every bound the schema has is
// checked again here, with those it leaves out (SPEC §11.3's
// Validation), and for a revision, the revised-plan rules (checkStatuses,
// SPEC §11.3). Its error joins a *ruleError for every rule broken, each naming the
// item and field, and any error checking a rule, which is no *ruleError
// (#311). Nothing may be written from an output that fails. A task, at
// planning only once it's re-planned at its attempt cap (SPEC §8.3), gets
// a task outcome alone (checkReplanTask), and an epic or a story never
// does.
func checkPlan(out planOutput, f planFacts) error {
	var errs []error
	fail := func(rule, format string, args ...any) {
		errs = append(errs, &ruleError{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}
	switch task := f.Class&state.AnyTask != 0; {
	case task && out.Outcome != outcomeTask:
		fail(ruleOutcome, "a task re-planned at its attempt cap gets a task, never %q", out.Outcome)
	case out.Outcome == outcomeTask:
		checkReplanTask(out, f, fail)
	case out.Outcome == outcomePlan:
		if out.Plan == nil || len(out.Questions) > 0 || out.Task != nil {
			fail(ruleOutcome, "a plan has a plan, and no questions")
		}
		if out.Plan != nil {
			if err := checkPlanBody(*out.Plan, f, fail); err != nil {
				errs = append(errs, err)
			}
		}
	case out.Outcome == outcomeQuestions:
		if out.Plan != nil || len(out.Questions) == 0 || out.Task != nil {
			fail(ruleOutcome, "a question round has questions, and no plan")
		}
		checkQuestions(out.Questions, interviewFacts{MaxQuestions: f.MaxQuestions, Class: f.Class}, fail)
		text := renderQuestions(interviewOutput{Questions: directionQuestions(out.Questions)}, f.Issue, f.Round, roundReplyThumb, f.Notify)
		if n := textLen(text); n > maxText-textRoom {
			fail(ruleLength, "the question round's comment is %d characters, over %d", n, maxText-textRoom)
		}
	default:
		fail(ruleOutcome, "unknown outcome %q", out.Outcome)
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("check planner output: %w", errors.Join(errs...))
}

// checkReplanTask is checkPlan's rules for a task outcome: it has a task
// and nothing else, and only a task re-planned at its attempt cap gets one
// (rule outcome); its sections are held to the interviewer's task rules,
// with the config's scopes (checkTask); its reason is one line; and its
// body, as replanBody renders it, is within the length the interviewer's
// task body is held to.
func checkReplanTask(out planOutput, f planFacts, fail func(string, string, ...any)) {
	if out.Task == nil || out.Plan != nil || len(out.Questions) > 0 {
		fail(ruleOutcome, "task has a task and nothing else")
	}
	if f.Class&state.AnyTask == 0 {
		fail(ruleOutcome, "task is only for a task re-planned at its attempt cap, never an epic or a story")
		return
	}
	if out.Task == nil {
		return
	}
	checkTask(out.Task.interviewTask, interviewFacts{Scopes: f.Scopes}, fail)
	if !oneLine(out.Task.Reason) {
		fail(ruleOneLine, "the reason: %q", out.Task.Reason)
	}
	if n := textLen(f.replanBody(*out.Task)); n > maxText-textRoom {
		fail(ruleLength, "the body is %d characters, over %d", n, maxText-textRoom)
	}
}

// checkPlanBody checks a plan's rules, calling fail for each one broken,
// and returns an error only when a rule can't be checked. A revision's
// kept and dropped items carry an ID and a title only, so of
// the item rules they're held to the ID's, the title's and the links':
// a kept item's links are its approved item's (planPrior.keptDeps), and a
// dropped one has none. max-tasks counts the open and new tasks: the
// changed and new ones, and the kept ones whose child isn't closed. And
// sub-issues counts only the new items, as the rest are sub-issues
// already.
func checkPlanBody(p planBody, f planFacts, fail func(string, string, ...any)) error {
	switch {
	case p.Kind != planStories && p.Kind != planTasks:
		fail(ruleStructure, "unknown plan kind %q", p.Kind)
	case f.Class == state.ClassEpic:
	case f.Class&state.AnyStory != 0:
		if p.Kind != planTasks {
			fail(ruleStructure, "a story's plan has tasks, not %s", p.Kind)
		}
	default:
		fail(ruleStructure, "only an epic or a story is planned")
	}
	if len(p.Items) == 0 {
		fail(ruleStructure, "the plan has no items")
	}
	if strings.TrimSpace(p.Summary) == "" {
		fail(ruleStructure, "the plan has no summary")
	}
	line := func(what, s string) {
		if !oneLine(s) {
			fail(ruleOneLine, "%s: %q", what, s)
		}
	}
	line("why", p.Why)
	line("order", p.Order)
	// visible is every field the plan comment shows, for the file-paths
	// rule (SPEC §11.3). Of a task's body, only a human task's
	// "Done when" text is shown.
	visible := []rendered{{"the why", p.Why}, {"the summary", p.Summary}, {"the message", p.Message}, {"the order", p.Order}}
	for i, a := range p.Assumptions {
		what := "assumption " + strconv.Itoa(i+1)
		line(what, a)
		visible = append(visible, rendered{what, a})
	}

	ids := map[string]bool{}
	kept := f.Prior.keptDeps(p)
	depsOf := planDepsOf(p, kept)
	blocking := map[string]int{}
	for _, it := range p.Items {
		for _, d := range depsOf(it) {
			blocking[d]++
		}
	}
	tasks, added := 0, 0
	for i, it := range p.Items {
		at := it.ID
		if !planItemIDRE.MatchString(it.ID) {
			at = "item " + strconv.Itoa(i+1)
		}
		switch {
		case !planItemIDRE.MatchString(it.ID):
			fail(ruleItemID, "%s's ID %q isn't S<n> or T<n>", at, it.ID)
		case ids[it.ID]:
			fail(ruleItemID, "%s is the ID of more than one item", at)
		case p.Kind == planStories && it.ID[0] != 'S':
			fail(ruleItemID, "%s is in a plan of stories, whose IDs start with S", at)
		case p.Kind == planTasks && it.ID[0] != 'T':
			fail(ruleItemID, "%s is in a plan of tasks, whose IDs start with T", at)
		}
		ids[it.ID] = true

		line(at+"'s title", it.Title)
		if n := blocking[it.ID]; n > planMaxLinks {
			fail(ruleLinks, "%s blocks %d items, over %d", at, n, planMaxLinks)
		}
		if f.Prior == nil || it.Status == planNew {
			added++
		}
		if planBare(it.Status) && f.Prior != nil {
			// A kept or dropped item: checkStatuses checks it has nothing
			// else, and a kept one's links are counted below.
			visible = append(visible, rendered{at + "'s title", it.Title})
			if n := len(depsOf(it)); n > planMaxLinks {
				fail(ruleLinks, "%s is blocked by %d items, over %d", at, n, planMaxLinks)
			}
			if p.Kind == planTasks && it.Status == planKept && !f.Prior.closed(it.ID) {
				tasks++
			}
			continue
		}
		line(at+"'s outcome", it.Outcome)
		if len(it.Criteria) == 0 {
			fail(ruleStructure, "%s has no criteria", at)
		}
		visible = append(visible, rendered{at + "'s title", it.Title}, rendered{at + "'s outcome", it.Outcome})
		for j, c := range it.Criteria {
			what := fmt.Sprintf("%s's criterion %d", at, j+1)
			line(what, c)
			visible = append(visible, rendered{what, c})
		}

		if it.Priority != "" && !slices.Contains(planPriorities, it.Priority) {
			fail(rulePriority, "%s's priority %q isn't p0 to p3", at, it.Priority)
		}
		if _, ok := f.Models.Resolve(it.Model); it.Model != "" && !ok {
			fail(ruleModel, "%s's model %q isn't in models.allowed", at, it.Model)
		}
		if it.Effort != "" && !config.ValidEffort(it.Effort) {
			fail(ruleEffort, "%s's effort %q isn't one of %s", at, it.Effort, strings.Join(config.EffortLevels(), ", "))
		}
		if n := len(it.DependsOn); n > planMaxLinks {
			fail(ruleLinks, "%s is blocked by %d items, over %d", at, n, planMaxLinks)
		}

		if p.Kind == planStories {
			if it.Scope != "" || it.Human || it.Task != nil || it.HumanTask != nil {
				fail(ruleStructure, "%s is a story, with no scope, human, task or human_task", at)
			}
		}
		if p.Kind == planTasks {
			tasks++
			switch {
			case (it.Task == nil) == (it.HumanTask == nil):
				fail(ruleStructure, "%s has %s, not exactly one of task and human_task", at, planBodies(it))
			case it.Human != (it.HumanTask != nil):
				fail(ruleStructure, "%s has human %v with %s", at, it.Human, planBodies(it))
			}
			if it.Scope == "" {
				fail(ruleScope, "%s has no scope", at)
			} else if !slices.Contains(f.Scopes, it.Scope) {
				fail(ruleScope, "%s's scope %q isn't on the list", at, it.Scope)
			}
		}
		if t := it.Task; t != nil {
			for _, s := range []rendered{{"context", t.Context}, {"change", t.Change}, {"test plan", t.TestPlan}} {
				if strings.TrimSpace(s.text) == "" {
					fail(ruleStructure, "%s's task body has no %s", at, s.what)
				}
			}
			if len(t.DefinitionOfDone) == 0 {
				fail(ruleStructure, "%s's task body has no definition of done", at)
			}
			for j, d := range t.DefinitionOfDone {
				line(fmt.Sprintf("%s's definition of done %d", at, j+1), d)
			}
		}
		if h := it.HumanTask; h != nil {
			checkHumanTask(at, *h, true, fail)
			visible = append(visible, rendered{at + "'s done when", h.DoneWhen.Text})
		}
	}
	switch {
	case p.Kind != planTasks || tasks <= f.MaxTasks:
	case f.Prior != nil:
		fail(ruleMaxTasks, "%d open and new tasks, over plan.max_tasks of %d: closed kept tasks don't count", tasks, f.MaxTasks)
	default:
		fail(ruleMaxTasks, "%d tasks, over plan.max_tasks of %d", tasks, f.MaxTasks)
	}
	if n := f.SubIssues + added; n > planMaxSubIssues {
		what := plural(added, "item", "items")
		if f.Prior != nil {
			what = "new " + what
		}
		fail(ruleSubIssues, "%d sub-issues already and %d %s make %d, over %d", f.SubIssues, added, what, n, planMaxSubIssues)
	}
	checkStatuses(p, f.Prior, fail)
	checkPlanDeps(p, ids, f.Prior, fail)
	for _, v := range visible {
		if path := planFilePath(v.text); path != "" {
			fail(ruleFilePaths, "%s names the file path %q", v.what, path)
		}
	}
	return checkPlanLength(p, f, fail)
}

// planBodies names which of task and human_task it has, for a detail.
func planBodies(it planItem) string {
	switch {
	case it.Task != nil && it.HumanTask != nil:
		return "task and human_task"
	case it.Task != nil:
		return "task"
	case it.HumanTask != nil:
		return "human_task"
	}
	return "neither task nor human_task"
}

// checkHumanTask checks that a human task fills every field of the SPEC
// §9.3 template, the one-line fields are one line, and its "Done when"
// check, if any, is valid (validCheck). With kinded, for a planned human
// task or the implementer's hand-off, its kind is one of humanKinds (rule
// human-kind), and its goal doesn't test, confirm or check something
// (humanGoalVerb, rule human-goal). The interviewer's human task has no
// kind yet, so it passes kinded false.
func checkHumanTask(at string, h planHumanTask, kinded bool, fail func(string, string, ...any)) {
	if kinded {
		if !validHumanKind(h.Kind) {
			fail(ruleHumanKind, "%s's kind %q isn't one of %s", at, h.Kind, strings.Join(humanKinds, ", "))
		}
		if v := humanGoalVerb(h.Goal); v != "" {
			fail(ruleHumanGoal, "%s's goal starts with %q: testing, confirming or checking something is never a human task, as the daemon verifies", at, v)
		}
	}
	filled := func(what, s string) {
		switch {
		case strings.TrimSpace(s) == "":
			fail(ruleHumanTask, "%s's %s is empty", at, what)
		case !oneLine(s):
			fail(ruleOneLine, "%s's %s: %q", at, what, s)
		}
	}
	filled("goal", h.Goal)
	filled("why it blocks", h.WhyBlocks)
	if len(h.Steps) == 0 {
		fail(ruleHumanTask, "%s has no steps", at)
	}
	for j, s := range h.Steps {
		filled("step "+strconv.Itoa(j+1), s)
	}
	if len(h.Links) == 0 {
		fail(ruleHumanTask, "%s has no links", at)
	}
	for j, l := range h.Links {
		filled("link "+strconv.Itoa(j+1), l)
	}
	filled("done when", h.DoneWhen.Text)
	filled("estimated time", h.EstimatedTime)
	if c := h.DoneWhen.Check; c != nil {
		if err := validCheck(*c); err != nil {
			fail(ruleDoneWhen, "%s's %v", at, err)
		}
	}
}

// humanGoalVerbs are the verbs a human task's goal may not lead with (rule
// human-goal, SPEC §11.3), each in its bare, -s, -ing and past forms, so
// "Testing the login flow" fails as "Test the login flow" does: testing,
// confirming or checking something is never a human task. The rule reads
// only the leading verb, after an optional "Please", so a goal such as "Add
// a ruleset requiring the check issuedog/verify" passes.
var humanGoalVerbs = []string{
	"test", "tests", "testing", "tested",
	"try", "tries", "trying", "tried",
	"confirm", "confirms", "confirming", "confirmed",
	"check", "checks", "checking", "checked",
	"verify", "verifies", "verifying", "verified",
	"validate", "validates", "validating", "validated",
	"ensure", "ensures", "ensuring", "ensured",
	"make sure", "makes sure", "making sure", "made sure",
	"see", "sees", "seeing", "saw", "seen",
	"review", "reviews", "reviewing", "reviewed",
	"inspect", "inspects", "inspecting", "inspected",
	"observe", "observes", "observing", "observed",
}

// humanGoalVerb is the verb of humanGoalVerbs that goal leads with, after
// an optional "Please", case-insensitive, as goal words it, or "" when it
// leads with none.
func humanGoalVerb(goal string) string {
	words := strings.Fields(goal)
	word := func(i int) string {
		if i >= len(words) {
			return ""
		}
		return strings.ToLower(strings.TrimFunc(words[i], func(r rune) bool { return !unicode.IsLetter(r) }))
	}
	start := 0
	if word(0) == "please" {
		start = 1
	}
	for _, v := range humanGoalVerbs {
		n := len(strings.Fields(v))
		lead := make([]string, n)
		for i := range lead {
			lead[i] = word(start + i)
		}
		if strings.Join(lead, " ") == v {
			return strings.Join(words[start:start+n], " ")
		}
	}
	return ""
}

// The bounds of a "Done when" check's values (SPEC §11.3's "A human
// task's check").
const (
	planMaxLabel    = 50  // characters in a label's name, as GitHub caps it
	planMaxContains = 256 // bytes of a file's contains text
)

// validCheck reports whether c is a "Done when" check the daemon can run:
// a known kind, exactly that kind's fields, and values within the bounds
// of SPEC §11.3's "A human task's check":
//   - label: a label of at most 50 characters, and not "." or "..", which
//     go-github refuses or reads as the label list;
//   - issue-type: an issue type that isn't empty, on one line;
//   - file: a path from the repo root, on one line, with no leading "/",
//     no backslash, and no "", "." or ".." segment, and, if set, contains
//     of at most 256 bytes on one line;
//   - ruleset: a check name that isn't empty, on one line;
//   - installation: an owner that's a user's or organization's login.
//
// checkPlan checks a plan's checks with it, and checkFromPlan checks the
// check a human task records and runs with it (SPEC §9.3), so the two
// can't differ. Its error names every value out
// of bounds.
func validCheck(c planCheck) error {
	var bad []string
	fields := map[string]string{"label": c.Label, "issue_type": c.IssueType, "path": c.Path, "contains": c.Contains, "check": c.Check, "owner": c.Owner}
	var own []string
	switch c.Kind {
	case planCheckLabel:
		own = []string{"label"}
		switch n := utf8.RuneCountInString(c.Label); {
		case !oneLine(c.Label):
			bad = append(bad, fmt.Sprintf("label %q isn't one line", c.Label))
		case n > planMaxLabel:
			bad = append(bad, fmt.Sprintf("label is %d characters, over %d", n, planMaxLabel))
		case c.Label == "." || c.Label == "..":
			bad = append(bad, fmt.Sprintf("label %q isn't a label's name", c.Label))
		}
	case planCheckIssueType:
		own = []string{"issue_type"}
		if !oneLine(c.IssueType) {
			bad = append(bad, fmt.Sprintf("issue_type %q isn't one line", c.IssueType))
		}
	case planCheckFile:
		own = []string{"path", "contains"}
		if why := badCheckPath(c.Path); why != "" {
			bad = append(bad, fmt.Sprintf("path %q %s", c.Path, why))
		}
		if c.Contains != "" {
			if !oneLine(c.Contains) {
				bad = append(bad, fmt.Sprintf("contains %q isn't one line", c.Contains))
			}
			if n := len(c.Contains); n > planMaxContains {
				bad = append(bad, fmt.Sprintf("contains is %d bytes, over %d", n, planMaxContains))
			}
		}
	case planCheckRuleset:
		own = []string{"check"}
		if !oneLine(c.Check) {
			bad = append(bad, fmt.Sprintf("check %q isn't one line", c.Check))
		}
	case planCheckInstallation:
		own = []string{"owner"}
		if m := ivLoginRE.FindStringSubmatch(c.Owner); m == nil || m[2] != "" || len(m[1]) > ivMaxLogin {
			bad = append(bad, fmt.Sprintf("owner %q isn't a user's or organization's login", c.Owner))
		}
	default:
		return fmt.Errorf("check has the unknown kind %q", c.Kind)
	}
	for _, name := range []string{"label", "issue_type", "path", "contains", "check", "owner"} {
		if fields[name] != "" && !slices.Contains(own, name) {
			bad = append(bad, fmt.Sprintf("%s isn't a field of kind %s", name, c.Kind))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("%s check: %s", c.Kind, strings.Join(bad, "; "))
}

// badCheckPath is why path isn't a file check's path, or "" if it is one.
func badCheckPath(path string) string {
	switch {
	case !oneLine(path):
		return "isn't one line"
	case strings.HasPrefix(path, "/"):
		return "starts with /"
	case strings.Contains(path, `\`):
		return "has a backslash"
	case strings.TrimLeft(path, " \t") != path:
		return "starts with a space"
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Sprintf("has the segment %q", seg)
		}
	}
	return ""
}

// checkPlanDeps checks each item's dependencies: no unknown ID, no item
// depending on itself, naming an item twice or, in a revision, naming a
// dropped item, and no cycle. ids is the plan's item IDs. For a revision,
// against pr, the cycle check counts the kept items' dependencies
// (planPrior.keptDeps) with the others: a kept item names none of its own,
// and a dropped one has none. For a first plan, pr is nil.
func checkPlanDeps(p planBody, ids map[string]bool, pr *planPrior, fail func(string, string, ...any)) {
	kept := pr.keptDeps(p)
	dropped := map[string]bool{}
	for _, it := range p.Items {
		dropped[it.ID] = dropped[it.ID] || pr != nil && it.Status == planDropped
	}
	deps := map[string][]string{}
	for _, it := range p.Items {
		if pr != nil && it.Status == planKept {
			deps[it.ID] = append(deps[it.ID], kept[it.ID]...)
		}
		seen := map[string]bool{}
		for _, d := range it.DependsOn {
			switch {
			case d == it.ID:
				fail(ruleDependsOn, "%s depends on itself", it.ID)
			case !ids[d]:
				fail(ruleDependsOn, "%s depends on %q, which isn't an item of this plan", it.ID, d)
			case dropped[d]:
				fail(ruleDependsOn, "%s depends on %s, which is dropped", it.ID, d)
			case seen[d]:
				fail(ruleDependsOn, "%s depends on %s more than once", it.ID, d)
			default:
				deps[it.ID] = append(deps[it.ID], d)
			}
			seen[d] = true
		}
	}
	// A depth-first search, in plan order, finds each cycle by the
	// dependency that closes it, and names it from where it starts.
	const (
		unseen = iota
		onPath
		done
	)
	mark := map[string]int{}
	var path []string
	var visit func(id string)
	visit = func(id string) {
		mark[id] = onPath
		path = append(path, id)
		for _, d := range deps[id] {
			switch mark[d] {
			case unseen:
				visit(d)
			case onPath:
				cycle := append(slices.Clone(path[slices.Index(path, d):]), d)
				fail(ruleCycle, "%s", strings.Join(cycle, " → "))
			}
		}
		path = path[:len(path)-1]
		mark[id] = done
	}
	for _, it := range p.Items {
		if mark[it.ID] == unseen && ids[it.ID] {
			visit(it.ID)
		}
	}
}

// Links are left out of the text planFilePath looks in: a link may well
// point at a file, and that's no file path in the plan's text.
var (
	// planLinkRE is a URL, bare, in an autolink or as a link's or link
	// reference definition's destination. A link's text stays.
	planLinkRE = regexp.MustCompile(`(?i)\]\([^)]*\)|\]:[ \t]*\S+|<[a-z][a-z0-9+.-]*:[^>\s]*>|\b(?:[a-z][a-z0-9+.-]*://|www\.)\S+`)
	// planPathWordRE is a whole word with a slash in it: a run of letters,
	// digits, "_", ".", "-" and "/". planFilePath tells a file path from
	// prose by its parts.
	planPathWordRE = regexp.MustCompile(`[\w./-]*/[\w./-]*`)
	// planPathExtRE is a file name's extension: a lowercase letter, then
	// any lowercase letters and digits, as a file's almost always is, such
	// as "v", "go", "ps1" or "mp4". A version, such as the "3" of "1.3",
	// and a Go name, such as "http.Handler", have none.
	planPathExtRE = regexp.MustCompile(`\.[a-z][a-z0-9]*$`)
	// planPathModuleRE is a Go module's major version, such as the "v3" of
	// "gopkg.in/yaml.v3", which looks like an extension but isn't one.
	planPathModuleRE = regexp.MustCompile(`\.v[0-9]+$`)
	// planPathLetterRE is a letter, which a file path's directory has: the
	// "1.2" of "1.2/1.3", or the "2.7" of "2.7/3.x", is a version.
	planPathLetterRE = regexp.MustCompile(`[A-Za-z]`)
	// planPathVersionRE is a directory made only of versions with a dot,
	// such as the "2.x" of "2.x/3.x" or the "v18.x" of "v18.x/v20.x", whose
	// letters don't count. A directory "x" or "v2" isn't one.
	planPathVersionRE = regexp.MustCompile(`^v?[0-9]+(?:\.(?:[0-9]+|x))+(?:/v?[0-9]+(?:\.(?:[0-9]+|x))+)*$`)
	// planPathNamesRE is a word of capitalized names, such as
	// "Express/Node.js". It's names, not a path, only when the last is a
	// planFrameworks name: "Components/Button.js" and
	// "Assets/Scripts/Player.cs" are paths.
	planPathNamesRE = regexp.MustCompile(`^[A-Z][\w.-]*(?:/[A-Z][\w.-]*)+$`)
	// planFrameworks are the frameworks whose names end like a file's, as
	// prose writes them.
	planFrameworks = []string{
		"Chart.js", "D3.js", "Express.js", "Glimmer.js", "Koa.js", "Nest.js", "Next.js", "Node.js",
		"Nuxt.js", "Passport.js", "React.js", "Socket.io", "Three.js", "Vue.js", "Vuex.js",
	}
)

// planFilePath is the first file path in text outside a link, or "". A
// file path, as SPEC §11.3's file-paths rule defines one, is a word with a
// directory and a file extension. A bare file name, with no directory,
// isn't one. So that prose with a slash passes (#311):
//   - the extension is a lowercase letter, then any lowercase letters
//     and digits, and isn't a module's version;
//   - the directory has a letter, outside a directory of versions;
//   - the word isn't capitalized names, the last a known framework's
//     (#439).
//
// A dot that ends a sentence isn't the word's.
func planFilePath(text string) string {
	for _, w := range planPathWordRE.FindAllString(planLinkRE.ReplaceAllString(text, " "), -1) {
		w = strings.TrimRight(w, ".")
		i := strings.LastIndex(w, "/")
		dir, file := w[:i], w[i+1:]
		if planPathExtRE.MatchString(file) && !planPathModuleRE.MatchString(file) &&
			planPathLetterRE.MatchString(dir) && !planPathVersionRE.MatchString(dir) &&
			(!planPathNamesRE.MatchString(w) || !slices.Contains(planFrameworks, file)) {
			return w
		}
	}
	return ""
}

// checkPlanLength checks that the whole plan comment, planCommentBody, fits
// GitHub's limit with textRoom to spare (#256's verify). The data is about
// 40% of the plan's JSON, so the text alone could fit a comment GitHub
// then refuses on every attempt. A comment that can't be built is its
// error, not a broken rule (#311).
func checkPlanLength(p planBody, f planFacts, fail func(string, string, ...any)) error {
	body, err := planCommentBody(p, f)
	if err != nil {
		return fmt.Errorf("check the plan comment's length: %w", err)
	}
	if n := textLen(body); n > maxText-textRoom {
		fail(ruleLength, "the plan comment is %d characters, with its markers, over %d", n, maxText-textRoom)
	}
	return nil
}

// planCommentBody is the plan comment p is posted as under f, as
// Applier.Transition writes it: the rendered plan, the move's transition
// marker, with f.Fields, the plan-data marker, with a revision's kept
// items in full (planPrior.keptData), and the plan revision
// marker. Only the run's ID stands in, planLengthRunID, as long as the
// real one.
func planCommentBody(p planBody, f planFacts) (string, error) {
	to := state.PlanReview
	if f.NoReview {
		to = state.Planned
	}
	fields := maps.Clone(f.Fields)
	if fields == nil {
		fields = map[string]string{}
	}
	fields["from"], fields["to"], fields["rev"], fields["run"] = string(state.Planning), string(to), strconv.Itoa(f.Rev), planLengthRunID
	transition, err := github.FormatMarker(github.Marker{Kind: "transition", Fields: fields})
	if err != nil {
		return "", fmt.Errorf("the plan comment's transition marker: %w", err)
	}
	m, err := planDataMarker(f.Prior.keptData(p))
	if err != nil {
		return "", fmt.Errorf("the plan comment's %w", err)
	}
	data, err := github.FormatMarker(m)
	if err != nil {
		return "", fmt.Errorf("the plan comment's plan-data marker: %w", err)
	}
	body, err := planRevision(join(github.Escape(renderPlan(p, f.view())), transition+"\n"+data), f.Rev)
	if err != nil {
		return "", fmt.Errorf("the plan comment's %w", err)
	}
	return body, nil
}
