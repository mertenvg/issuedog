package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file files a story verification's findings (SPEC §10.3, On
// failure): each finding a task the App files under the story, at ready,
// worked on the story's branch, then the filed record on the story, as a
// pass's follow-ups are filed (followup_file.go).

// StoryFindingsVisit files the findings of a story's verifications (SPEC
// §10.3): the loop calls it after FollowUpsVisit, so in step 1. The
// verification's comment is the input, so a replay, a restart or a crash
// between the comment and the filing changes nothing: the next visit files
// what the comment lists. A closed issue gets nothing, and nor does one
// that isn't a story or an epic planned into tasks (storyIssue).
//
// It acts on each clean story-verify marker with verdict=findings, a run
// and a tip, in a comment (markerCommentOf), as FollowUpsVisit acts on a
// pass's: one in a comment someone else edited isn't read (Derive). Once a
// clean filed record with the run stands (state.FiledRecord), or a
// followups state error was reported, or acknowledged, under the comment's
// key (followUpsErrKey), it skips the comment before any read or write, so
// an unchanged visit costs nothing. Otherwise storyFindingsFile files them.
func (st *Step) StoryFindingsVisit(ctx context.Context, s *github.Snapshot) error {
	wrap := func(err error) error {
		return fmt.Errorf("findings of %s/%s#%d: %w", st.Owner, st.Repo, s.Number, err)
	}
	if s.Closed {
		return nil
	}
	d, err := st.Dirty(ctx, s, st.trustOnceTrust())
	if err != nil {
		return wrap(err)
	}
	is := state.Derive(s, st.AppSlug, d.Has)
	for i, m := range is.Markers {
		run, tip := m.Fields["run"], m.Fields["tip"]
		if m.Kind != storyVerifyKind || m.Fields["verdict"] != verdictFindings || run == "" || tip == "" {
			continue
		}
		c, ok := markerCommentOf(s, is, i)
		if !ok {
			continue
		}
		if _, done := state.FiledRecord(is, run); done {
			continue
		}
		key := followUpsErrKey(c.ID, is.TransitionComment)
		if is.Reported(followUpsErrKind, key) {
			logr.Debugf("%s/%s#%d: the findings of comment %d wait for it to move, as the state error keyed %s reported why they can't be filed",
				st.Owner, st.Repo, s.Number, c.ID, key)
			continue
		}
		if story, err := storyIssue(s, st.AppSlug, d.Has); err != nil || !story {
			logr.Debugf("%s/%s#%d: the findings of comment %d aren't filed, as it isn't a story or an epic planned into tasks (%v)",
				st.Owner, st.Repo, s.Number, c.ID, err)
			return nil
		}
		if err := st.storyFindingsFile(ctx, s, run, tip, c, key); err != nil {
			return wrap(err)
		}
	}
	return nil
}

// storyFindingsFile files the findings of run's verification of story s at
// tip, whose comment is c, then posts its record (StoryFindingsVisit). It
// reads the findings back (readStoryVerifyData), describes each one's task
// before any write (storyFindingsDescribe), lists the ones filed already,
// among the issues listed since c and s's sub-issues (followUpsFind), and
// then, for each finding in order: files its task unless found
// (storyFindingWrite), links it under s unless linked (storyFindingLink),
// and gives it its first move, intake → ready on TriggerCreated, keyed
// run=<run> (firstMove). Last it posts the filed record on s
// (followUpsRecord), naming each task, found or filed. So each write is
// checked first, and the record stands only once every task does (SPEC
// §5.2). s and each task are reported to Touched before the writes to
// them. A failure no later pass gets past (followUpsStuck) is reported on
// s under key (followUpsStuckReport), and isn't returned.
func (st *Step) storyFindingsFile(ctx context.Context, s *github.Snapshot, run, tip string, c github.Comment, key string) error {
	link := waitLink(st.Owner, st.Repo, s.Number, c.ID)
	fail := func(err error) error {
		var stuck *followUpsStuck
		if !errors.As(err, &stuck) {
			return fmt.Errorf("comment %d: %w", c.ID, err)
		}
		cause := fmt.Errorf("findings of %s/%s#%d, comment %d: %w", st.Owner, st.Repo, s.Number, c.ID, err)
		if err := st.followUpsStuckReport(ctx, s, fmt.Sprintf("the findings of [this verification](%s)", link), key, stuck, cause); err != nil {
			return fmt.Errorf("comment %d: %w", c.ID, err)
		}
		return nil
	}
	fs, ok, err := readStoryVerifyData(c, st.AppSlug)
	if err == nil && (!ok || len(fs) == 0) {
		return nil
	}
	st.touch(s.Number) // the visit writes to it: the record, or the state error
	if err != nil {
		return fail(&followUpsStuck{why: "its findings don't read back from the verification's comment", err: err})
	}
	pri := "p" + strconv.Itoa(priority(s))
	children, err := storyFindingsDescribe(s.Number, link, run, tip, pri, fs, st.IssueTypes, st.Scopes, st.Notify)
	if err != nil {
		return fail(err)
	}
	found, err := st.followUpsFind(ctx, s.Number, s.Number, run, c.CreatedAt)
	if err != nil {
		return fmt.Errorf("comment %d: %w", c.ID, err)
	}
	filed := make([]filedChild, len(children))
	for k, ch := range children {
		f, ok := found[ch.Item]
		var created *github.Snapshot // the task filed in this visit, as the create answered
		if !ok {
			if f, created, err = st.storyFindingWrite(ctx, s.Number, run, ch); err != nil {
				return fail(err)
			}
		}
		if err := st.storyFindingLink(ctx, s.Number, ch.Item, f); err != nil {
			return fail(err)
		}
		st.touch(f.Number)
		what := "the task of finding " + ch.Item + " of its verification in run " + run
		text := fmt.Sprintf("Filed from story #%d's verification at `%s`, as finding %s.", s.Number, tip, ch.Item)
		if err := st.firstMove(ctx, s.Number, f.Number, what, state.Ready, state.Key{Field: "run", ID: run}, text, created); err != nil {
			return fmt.Errorf("comment %d: %w", c.ID, err)
		}
		filed[k] = filedChild{Item: ch.Item, Number: f.Number, Title: ch.Title}
	}
	intro := fmt.Sprintf("I've filed the findings of [this verification](%s) as tasks under this story, each at `ready`:", link)
	if err := st.followUpsRecord(ctx, s, run, intro, filed); err != nil {
		return fmt.Errorf("comment %d: %w", c.ID, err)
	}
	return nil
}

// storyFindingsDescribe describes the task of each of fs, the findings of
// run's verification of story at tip, whose comment is at link, before any
// is filed, so a finding that can't be written as an issue stops the
// filing with nothing filed: one whose title is blank once it's on one
// line (followUpTitle), or whose body is over childMaxBody. Each task's
// body is renderFindingTask's, with pri, the story's priority, such as
// "p2", then the cc line for notify, then its origin marker, which names
// story, run, its item and tip, as
// origin verify=#<story> run=<run> item=F<k> tip=<SHA> (SPEC §5): read as
// a follow-up's (state.FollowUpOf), it makes the task one the daemon
// filed. Its labels are findingLabels'.
func storyFindingsDescribe(story int, link, run, tip, pri string, fs []storyFinding, issueTypes bool, scopes, notify []string) ([]followUpChild, error) {
	children := make([]followUpChild, 0, len(fs))
	for k, f := range fs {
		item := "F" + strconv.Itoa(k+1)
		title := followUpTitle(verifierFollowUp{Title: f.Title})
		if title == "" {
			return nil, &followUpsStuck{why: fmt.Sprintf("finding %s has no title an issue can have", item),
				err: fmt.Errorf("finding %s's title is blank once it's on one line", item)}
		}
		origin, err := github.FormatMarker(github.Marker{Kind: "origin", Fields: map[string]string{
			"verify": "#" + strconv.Itoa(story), "run": run, "item": item, "tip": tip}})
		if err != nil {
			return nil, fmt.Errorf("finding %s's origin marker: %w", item, err)
		}
		body := renderFindingTask(story, pri, tip, link, f, notify) + "\n\n" + origin
		if n := textLen(body); n > childMaxBody {
			return nil, &followUpsStuck{why: fmt.Sprintf("the task of finding %s would be too long to file", item),
				err: fmt.Errorf("finding %s's body is %d characters, over %d", item, n, childMaxBody)}
		}
		labels, typ, leftOff := findingLabels(f.Scope, pri, issueTypes, scopes)
		children = append(children, followUpChild{Item: item, Title: title, Body: body, Labels: labels, IssueType: typ,
			scopeLeftOff: leftOff, scope: f.Scope})
	}
	return children, nil
}

// findingLabels are a finding's task's labels (SPEC §10.3): type:task, but
// on a repo that uses issue types, where typ is "Task" instead, then
// scope:<scope> if scopes, config's, lists the finding's scope, then
// priority:<pri>, the story's, and stage:intake, for its first move to
// ready. A scope not on the list is left off, and leftOff is true, so the
// caller logs it; a finding of the daemon's own has none to leave off.
func findingLabels(scope, pri string, issueTypes bool, scopes []string) (labels []string, typ string, leftOff bool) {
	if issueTypes {
		typ = "Task"
	} else {
		labels = append(labels, "type:task")
	}
	if slices.Contains(scopes, scope) {
		labels = append(labels, "scope:"+scope)
	} else {
		leftOff = scope != ""
	}
	stage, _ := state.Intake.Label()
	return append(labels, "priority:"+pri, stage), typ, leftOff
}

// renderFindingTask is the body of the task filed for f, a finding of the
// verification of story at tip, whose comment is at link, without its
// origin marker (SPEC §10.3, §11.2), escaped: its header, with the story
// as parent, f's scope and pri, the story's priority; its Context, naming
// the story, the verification, the tip, f's criterion and class, and f's
// detail, fenced; its Change, to fix it on the story's branch, which the
// task is worked on; its Acceptance criteria, quoting f's criterion; its
// Definition of done and Test plan, in the daemon's own words; and the cc
// line for notify. f's fields are the verifier's text, so each is cleaned
// and defused (inline, bullets) or fenced (ivFenced).
func renderFindingTask(story int, pri, tip, link string, f storyFinding, notify []string) string {
	parts := []string{
		humanHeader(fmt.Sprintf("#%d", story), f.Scope, pri),
		fmt.Sprintf("## Context\n\nStory #%d's [verification](%s) found this defect at `%s`, the commit it verified. "+
			"It's a task in the story, so the story waits for it before it's verified again.\n\n%s\n\n%s",
			story, link, tip, bullets([]string{"Criterion: " + f.Criterion, "Class: " + f.Class}), ivFenced(f.Detail)),
		fmt.Sprintf("## Change\n\nFix this defect on story #%d's branch, the one whose name starts with `%s`, and nothing else.", story, taskBranchPrefix(story)),
		"## Acceptance criteria\n\n" + bullets([]string{"The story's criterion holds on the story branch: " + inline(f.Criterion)}),
		"## Definition of done\n\n" + bullets(failureDone),
		"## Test plan\n\nRun `verify.commands` and `verify.story_commands` on the fixed branch, and check the criterion above again.",
	}
	return github.Escape(strings.Join(append(parts, ccLines(notify)...), "\n\n"))
}

// storyFindingWrite files c, the task of a finding of run's verification
// of story, as the App, with its title, body, labels and issue type at
// once (CreateChild), and returns it, by its number and ID, with the
// snapshot the create answered with, for its first move, linked under no
// parent yet. A scope left off its labels is logged as a warning. A 422 is
// a failure no later pass gets past (childRefused).
func (st *Step) storyFindingWrite(ctx context.Context, story int, run string, c followUpChild) (childFound, *github.Snapshot, error) {
	is, err := st.Client.CreateChild(ctx, st.Owner, st.Repo, github.NewChild{Title: c.Title, Body: c.Body, Labels: c.Labels, Type: c.IssueType})
	if err != nil {
		if childRefused(err) {
			return childFound{}, nil, &followUpsStuck{why: fmt.Sprintf("GitHub refused to file the task of finding %s", c.Item),
				err: fmt.Errorf("file finding %s: %w", c.Item, err)}
		}
		return childFound{}, nil, fmt.Errorf("file finding %s: %w", c.Item, err)
	}
	n := is.GetNumber()
	logr.Infof("%s/%s#%d: filed #%d for finding %s of run %s's verification", st.Owner, st.Repo, story, n, c.Item, run)
	if c.scopeLeftOff {
		logr.Warnf("%s/%s#%d: filed #%d for finding %s of run %s's verification without a scope label, as its scope %q isn't on config's list",
			st.Owner, st.Repo, story, n, c.Item, run, c.scope)
	}
	return childFound{Number: n, ID: is.GetID()}, childCreated(is, story), nil
}

// storyFindingLink links f, the task of finding item, under story, unless
// it's a sub-issue of it already (followUpsFind). The story and f are
// reported to Touched first. A 422 is a failure no later pass gets past
// (childRefused), as for a story with 100 sub-issues, GitHub's cap, or a
// task someone linked under another parent.
func (st *Step) storyFindingLink(ctx context.Context, story int, item string, f childFound) error {
	if f.Linked {
		return nil
	}
	st.touch(story)
	st.touch(f.Number)
	if err := st.Client.AddSubIssue(ctx, st.Owner, st.Repo, story, f.ID); err != nil {
		err = fmt.Errorf("link #%d, the task of finding %s, under #%d: %w", f.Number, item, story, err)
		if childRefused(err) {
			return &followUpsStuck{why: fmt.Sprintf("GitHub refused to link #%d, the task of finding %s, under this story", f.Number, item), err: err}
		}
		return err
	}
	logr.Infof("%s/%s#%d: linked #%d, the task of finding %s, under it", st.Owner, st.Repo, story, f.Number, item)
	return nil
}
