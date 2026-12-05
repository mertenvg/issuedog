package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
)

// digestStoryTitle is the asking task's title, which tries a link, an
// image, a mention and a tag.
const digestStoryTitle = "Refuse ![x](https://e.example/p.png) [an](https://e.example) @eve <b> quote"

const (
	digestStoryPlanned = "<!-- issuedog:transition from=plan-review to=planned run=rp -->"
	digestStoryMarker  = "<!-- issuedog:transition from=planned to=planned round=3 run=run1 asker=implementer questions=2 task=2 -->"
	digestStoryAnswer  = "<!-- issuedog:transition from=planned to=planned round=3 cmd=r7 seen=102 task=2 -->"
	digestStoryTaskAt  = "The implementer's questions are round 3 on story #1, and this task waits there for the answer.\n\n" +
		"<!-- issuedog:transition from=in-progress to=clarifying round=3 run=run1 story=1 -->"
)

// digestStoryRound is the implementer's round 3 on story 1, asked for task
// 2, of two questions, as askOnStory posts it.
func digestStoryRound() string {
	q2 := storyRoundQuestion("Which status code?")
	q2.Recommended, q2.Others = interviewOption{Text: "410", Why: "it's gone"}, []string{"404", "409"}
	return renderStoryRound([]interviewQuestion{storyRoundQuestion("Refuse a quote at its expiry second?"), q2},
		1, 3, 2, implementerAgent, []string{"owner"}) + "\n\n" + digestStoryMarker
}

// digestStorySnaps are story 1 at planned with the comments given, and its
// task 2 at clarifying, waiting there on round 3, by number.
func digestStorySnaps(story ...string) map[int]*github.Snapshot {
	s := waitSnap(1, []string{"stage:planned", "type:story", "priority:p1"}, story...)
	s.Type = "story"
	task := waitSnap(2, []string{"stage:clarifying", "type:task"}, digestStoryTaskAt)
	task.Type, task.Parent, task.Title = "task", 1, digestStoryTitle
	return map[int]*github.Snapshot{1: s, 2: task}
}

// digestStoryIn is waitFind's input for issue n of snaps, holding them.
func digestStoryIn(snaps map[int]*github.Snapshot, n int) waitInput {
	in := waitIn(snaps[n], Dirt{})
	in.Snaps = snaps
	return in
}

// A story whose latest transition is a task's open round has one question
// item, keyed by the story and the round and linking the round comment:
// it names the round, the asker and the task by number and escaped title,
// copies the questions, and says a plain reply or a 👍 answers it. The
// rendered item is the question-story golden, which mentions nobody. With
// no snapshot of the task held, it names the task by number alone.
func TestWaitStoryRound(t *testing.T) {
	t.Parallel()
	snaps := digestStorySnaps(digestStoryPlanned, digestStoryRound())
	it := waitFindOne(t, digestStoryIn(snaps, 1))
	if it.Kind != waitQuestion || it.Key != "q-1-3" || it.Link != "https://github.com/o/r/issues/1#issuecomment-102" || it.Comment != 102 {
		t.Errorf("item = %s %s linking %s; want a question round keyed q-1-3 linking comment 102", it.Kind, it.Key, it.Link)
	}
	if a := it.Lines[0].Asked; a == nil || *a != (waitAsked{Round: 3, Asker: implementerAgent, Task: 2, Title: digestStoryTitle}) {
		t.Errorf("first line names %+v; want round 3, asked by the implementer on task 2 with its title", it.Lines[0].Asked)
	}
	if got := it.Lines[len(it.Lines)-1].Text; got != waitReplyStory {
		t.Errorf("last line = %q; want %q", got, waitReplyStory)
	}
	items := []waitItem{it}
	waitRank(items, snaps)
	body := digestRenderBody("", items)
	digestRenderGolden(t, "question-story", body)
	digestRenderCheck(t, body)

	bare := waitFindOne(t, waitIn(snaps[1], Dirt{}))
	if got := digestRenderItem(1, bare); !strings.Contains(got, "\n- Round 3, asked by the implementer working on #2, waits for an answer.\n") {
		t.Errorf("with no task held, the item =\n%s\nwant it to name #2 alone", got)
	}
}

// The asking task, at clarifying with story=, has no item of its own; the
// story's item is gone once the answer's move is written, and stands
// through a hold the story went back from.
func TestWaitStoryRoundEnds(t *testing.T) {
	t.Parallel()
	snaps := digestStorySnaps(digestStoryPlanned, digestStoryRound())
	if items, err := waitFind(digestStoryIn(snaps, 2)); err != nil || len(items) != 0 {
		t.Errorf("the asking task's items = %+v, %v; want none", items, err)
	}
	answered := digestStorySnaps(digestStoryPlanned, digestStoryRound(), "Answered.\n\n"+digestStoryAnswer)
	if items, err := waitFind(digestStoryIn(answered, 1)); err != nil || slices.ContainsFunc(items, func(it waitItem) bool { return it.Kind == waitQuestion }) {
		t.Errorf("the answered story's items = %+v, %v; want no question round", items, err)
	}
	held := digestStorySnaps(digestStoryPlanned, digestStoryRound(),
		"<!-- issuedog:transition from=planned to=held at=planned reason=owner cmd=5 -->",
		"<!-- issuedog:transition from=held to=planned cmd=6 seen=103 -->")
	if it := waitFindOne(t, digestStoryIn(held, 1)); it.Key != "q-1-3" || it.Link != "https://github.com/o/r/issues/1#issuecomment-102" {
		t.Errorf("after a hold, item %s links %s; want q-1-3 linking the round comment", it.Key, it.Link)
	}
}

// waitRank places a story's round as a question round: after an approval
// and before a flag that unblock as much, and among question rounds by
// the oldest issue, as an interviewer round ranks.
func TestWaitStoryRoundRank(t *testing.T) {
	t.Parallel()
	story := digestStorySnaps(digestStoryPlanned, digestStoryRound())[1]
	story.Labels = []string{"stage:planned"}
	approval := waitSnap(3, []string{"stage:spec-review"}, waitRevision(1, "The spec."))
	approval.Body = "The spec."
	flag := waitSnap(4, nil, "### Should issuedog handle #4?\n\n**1.** Handle it?\n\na. Yes (recommended): fits\nb. No\n\n"+waitFlagMarker("track"))
	round := waitSnap(5, []string{"stage:clarifying"}, waitRoundMarker(1, 2))
	snaps := map[int]*github.Snapshot{1: story, 3: approval, 4: flag, 5: round}
	var items []waitItem
	for _, n := range []int{5, 4, 3, 1} {
		got, err := waitFind(waitIn(snaps[n], Dirt{}))
		if err != nil || len(got) != 1 {
			t.Fatalf("#%d's items = %+v, %v; want one", n, got, err)
		}
		items = append(items, got...)
	}
	waitRank(items, snaps)
	var order []string
	for _, it := range items {
		order = append(order, it.Key)
	}
	if want := []string{"rev-3-1", "q-1-3", "q-5-1", "flag-4-401"}; !slices.Equal(order, want) {
		t.Errorf("order = %q; want %q", order, want)
	}
}

// Assignment assigns notify to the story while a task's round on it is
// open, and not to the asking task, and unassigns them from the story once
// the round is answered (SPEC §9.6).
func TestAssignStoryRound(t *testing.T) {
	t.Parallel()
	f := storyRoundFake(t, "planned")
	if err := storyRoundApply(t, f, storyRoundQuestion("Refuse a quote at its expiry second?")); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	pass := func(name string) {
		t.Helper()
		d := storyRoundDaemon(t, f)
		d.Assign, d.Config = true, &config.Config{Notify: []string{"owner"}}
		d.inputs = map[int][]github.Comment{}
		for n, s := range d.snaps {
			d.inputs[n] = nil
			d.digestCacheSet(s, nil, Dirt{}, nil, false, false)
		}
		if err := d.assignPass(t.Context(), nil); err != nil {
			t.Fatalf("%s: assignPass: %v", name, err)
		}
	}
	pass("the open round")
	assignees := func(n int) []string { return f.State().Issues[n-1].Assignees }
	if got := assignees(1); !slices.Equal(got, []string{"owner"}) {
		t.Errorf("the open round: the story's assignees = %q; want owner", got)
	}
	if got := assignees(2); len(got) != 0 {
		t.Errorf("the open round: the task's assignees = %q; want none", got)
	}
	f.AddComment(1, storyRoundBot, "Answered.\n\n<!-- issuedog:transition from=planned to=planned round=3 cmd=r7 task=2 -->")
	pass("the answered round")
	if got := assignees(1); len(got) != 0 {
		t.Errorf("the answered round: the story's assignees = %q; want none", got)
	}
}
