package daemon

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// What waits on the owner (SPEC §9.4, §9.6): which items there are, what
// each says, whose text is whose, and their order. It's two pure
// functions, which read only what they're given and do no I/O:
//   - waitFind lists one issue's items. Iterate calls it on each issue
//     right after step 1 succeeds on it (digestCacheSet, #160), with
//     the snapshot as step 1 left it, the Inputs it returned, the
//     issue's Dirt and, if it's held, its open discussion triggers
//     (Step.holdItemFind, #192), and caches the items by issue, whether
//     or not the digest is on. An issue whose step 1 fails keeps the
//     items it had.
//   - waitRank orders every issue's items, once per pass: it counts each
//     item's open descendants from the parents in all the snapshots held.
//
// Assignment (§9.6, #191) takes the same items, from the same cache, and
// assigns for any kind (assign.go), a hold among them (#192), but a pull
// request's, which assigns its PR (waitItem.AssignPR). A finished story's
// item (#278) and a pull request's are the ones both keep only while they
// stand, which they judge on each pass from what the poll listed
// (Daemon.digestDoneStands, Daemon.prItemStands).
//
// Which text is whose (SPEC §9.4): an item's Title is raw, and the
// digest's renderer (digestRenderTitle) escapes it. No line's Text is raw
// but a pull request's title (waitLine.PR), which it escapes the same way:
// each other is the App's, either this file's own words or copied from the
// App's own clean comment (waitLine.Copied). A hold's trigger line
// (waitLine.Hold) has no Text: its trigger's logins and title are raw, and
// digestRenderHold escapes them. Nor has a story round's line naming its
// asking task (waitLine.Asked), whose task title is raw, and which
// digestRenderAsked escapes.

// waitKind is a kind of item. The order's tie-break after the unblock
// count (SPEC §9.4, The order) goes by waitKind.rank: state errors, then
// discussion holds (#192), then approvals, then follow-ups waiting for
// their approval (SPEC §10.2), then questions, then human tasks (#287) and
// hand-offs, then flags, then finished stories (#278). A plan's approval
// (#270) and a pull request's review rank as an approval, a hand-off
// and a task stalled at verifying as a human task, and a task a revision
// dropped while its PR is open as a discussion hold, as each is an issue
// held for the owner: each is a kind of its own only for its key and its
// name.
type waitKind int

const (
	waitError waitKind = iota
	waitHold
	waitApproval
	waitQuestion
	waitFlag
	waitPlanApproval
	waitHuman
	waitDone
	waitHandoff
	waitFollowUp
	waitPR
	waitStalled
	waitDropped
)

// rank is k's place in SPEC §9.4's order of kinds, lowest first: a plan's
// approval and a pull request's are an approval's, as a PR waits for the
// owner's yes to finished work, a follow-up's comes after an approval's
// and before a question's, a human task's, a hand-off's and a stalled
// task's after a question's and before a flag's (#287), as each is an
// owner action a task waits on, a flag's after that, and a finished
// story's after every other kind's (#278), as story verification unblocks
// no other issue. A task a revision dropped while its PR is open ranks as
// a discussion hold. Any other kind ranks by its own value, so a kind
// appended later, unless it's mapped here, ranks after finished stories:
// each after waitDropped is above waitDone's rank.
func (k waitKind) rank() int {
	switch k {
	case waitDropped:
		return int(waitHold)
	case waitPlanApproval, waitPR:
		return int(waitApproval)
	case waitFollowUp:
		return int(waitApproval) + 1
	case waitQuestion:
		return int(waitApproval) + 2
	case waitHuman, waitHandoff, waitStalled:
		return int(waitApproval) + 3
	case waitFlag:
		return int(waitApproval) + 4
	case waitDone:
		return int(waitApproval) + 5
	}
	return int(k)
}

func (k waitKind) String() string {
	switch k {
	case waitError:
		return "error"
	case waitHold:
		return "hold"
	case waitApproval:
		return "approval"
	case waitQuestion:
		return "question"
	case waitFlag:
		return "flag"
	case waitPlanApproval:
		return "plan-approval"
	case waitHuman:
		return "human"
	case waitDone:
		return "done"
	case waitHandoff:
		return "handoff"
	case waitFollowUp:
		return "followup"
	case waitPR:
		return "pr"
	case waitStalled:
		return "stalled"
	case waitDropped:
		return "dropped"
	}
	return "kind" + strconv.Itoa(int(k))
}

// waitItem is one thing that waits on the owner.
type waitItem struct {
	Issue int
	Kind  waitKind
	// Key names the item across passes and restarts (SPEC §9.4), so the
	// digest can tell a new one (digestRenderNew): q-<n>-<round>,
	// rev-<n>-<rev> (rev-<n>-0 when there's no revision yet),
	// plan-<n>-<rev> for a plan's (plan-<n>-0 with no clean plan revision,
	// #270), flag-<n>-<comment id>,
	// err-<n>-<kind>-<key>, hold-<n>-<hold marker id> (holdItemOf),
	// human-<n> for a human task's (#287), done-<n> for a finished
	// story's (#278) or followup-<n> for a follow-up's (SPEC §10.2), of
	// each of which an issue has one at most, or
	// handoff-<n>-<comment id> for a hand-off's, naming its comment, or
	// pr-<n>-<PR number> for a pull request's, naming the PR, or
	// stalled-<n>-<run> for a task stalled at verifying, naming the run of
	// the pass that moved it out once already, or dropped-<n> for a task a
	// revision dropped while its PR is open, of which an issue has one at
	// most. A hold is announced by other keys than this one
	// (waitItem.news).
	Key string
	// Title is the issue's title. It's raw: anyone may have written it, so
	// the digest's renderer runs it through inline and github.Escape.
	Title string
	// Lines say what's being decided, the options with the recommended one
	// first and marked, and how to answer. None is raw (waitLine).
	Lines []waitLine
	// Link is where to answer: the comment that asks, or the issue itself
	// when that's in the body (waitLink), or a pull request's PR (prLink).
	Link string
	// Priority is the issue's priority:pN, 0 to 3, or 2 with none.
	Priority int
	// Unblocks is 1 plus the issue's open descendants and the open issues
	// it blocks. waitRank sets it, and waitFind leaves it 0.
	Unblocks int
	// Created is when the issue was opened, for SPEC §9.4's last
	// tie-break, the oldest issue. Comment is the ID of the comment Link
	// names, or state.BodyID, which orders two items of one kind on one
	// issue.
	Created time.Time
	Comment int64
	// Plan and Index place a plan's approval in the plan its issue was
	// filed from (#270, SPEC §9.4, Plan order): Plan is that plan's
	// issue number and Index the item's number in it, as 2 for S2, both
	// from the issue's origin marker (state.Issue.Origin, waitPlanOrder).
	// waitRank lists the approvals of one plan together, in item order.
	// They're 0 for every other item, and for an issue with no origin
	// marker, such as an epic, which ranks alone.
	Plan, Index int
	// Children are the children a finished story's record names (waitDone,
	// #278), in its order, and nil for every other item. waitFind doesn't
	// know whether they're closed, so it finds the item whatever they are,
	// and the digest and assignment keep it only while every one is listed
	// closed and no open issue is left below the story
	// (Daemon.digestDoneStands).
	Children []int
	// Moved is the comment holding a finished story's latest move into planned
	// (state.Issue.TransitionComment), which keys the comment that says it
	// finished (storyDonePass), and 0 for every other item.
	Moved int64
	// Unassigned marks an open closer state error posted while its issue
	// was closed (closerErrPostedClosed): the digest lists it, but it
	// assigns nobody (assign.go). It's unset for every other item.
	Unassigned bool
	// AssignPR is a pull request item's PR (waitPR), which assignment
	// assigns instead of the issue (assignPRs), and which the item stands
	// on only while the poll lists it open (Daemon.prItemStands). It's 0
	// for every other item.
	AssignPR int
	// ClosedPR is a stalled task's PR at pr-open, listed closed with its
	// close handed off already (stalledClosed), on which the item stands
	// only while the poll lists it closed and not merged
	// (Daemon.prStallStands). It's 0 for every other item.
	ClosedPR int
	// Kept is what the digest's body showed of an item read back from it
	// after a restart (digestkept.go), which is rendered as it was, and nil
	// for every item waitFind finds. A kept item has no Key, Title, Lines,
	// Plan or Children: only its Issue, Kind, Priority, Link and Comment are
	// read back, and its issue's Created, and with no snapshot held its
	// Kept.Blocking, are added for waitRank (Daemon.digestKeptRanked).
	Kept *waitKept
}

// waitLine is one line of an item. Its Text is the App's, never raw:
//   - Copied unset: this file's own words, with only numbers, stage names,
//     hashes and the kind and key of an App marker in them, none of which
//     holds a space or an angle bracket (github.FormatMarker).
//   - Copied set: a line copied from the App's own clean comment, as
//     posted. The App wrote it, but agent text in it was only made safe
//     for that comment (inline, github.Escape), and a state error's text
//     may quote a label or an error, so the digest's renderer
//     (digestRenderText) defuses and escapes it again (SPEC §9.4).
type waitLine struct {
	Text   string
	Copied bool
	// Question is a question line's number, from 1, or 0 for any other
	// line. Its Text is the question alone, without the number, the bold
	// or what it blocks.
	Question int
	// Option is an option line's letter, "a" to "d", under the question
	// line before it, or "". Its Text is what follows "a. ".
	Option string
	// Recommended marks the recommended option, which is always "a". Its
	// Text still says "(recommended)", and why, as the comment does.
	Recommended bool
	// Hold is a hold item's open trigger, or nil for any other line. Its
	// Text is "": digestRenderHold renders the trigger, whose By, Of and
	// Title are raw, and escapes them.
	Hold *holdItemTrigger
	// PR is the PR a pull request item's first line names, or a dropped
	// task's item's line on its PR, or 0 for any other line. Its Text is
	// then the PR's title, which is raw: anyone
	// with write access may have written it, so the digest's renderer
	// escapes it as an item's Title (digestRenderTitle).
	PR int
	// Asked is a story's question item's first line, naming the task that
	// asked, or nil for any other line. Its Text is "": digestRenderAsked
	// renders it, and escapes the task's title (waitAsked).
	Asked *waitAsked
}

// waitAsked is the first line of a story's question item (waitStoryRounds):
// round Round, which the Asker's run on task Task asked. Asker is the App
// marker's asker=, and Title is the task's title, which is raw: anyone may
// have written it, so digestRenderAsked escapes it as an item's Title. It's
// "" when the daemon holds no snapshot of the task.
type waitAsked struct {
	Round int
	Asker string
	Task  int
	Title string
}

// waitInput is what waitFind reads of one issue.
type waitInput struct {
	Owner, Repo, AppSlug string
	// S is the snapshot as step 1 left it, not a fresh read: a fresh one has
	// no SettingsEvent, which would end every labels error (#155's verify).
	S *github.Snapshot
	// Dirt is S's dirty content (Applier.Dirty).
	Dirt Dirt
	// Inputs are what step 1 returned on S (Step.Run).
	Inputs []github.Comment
	// CloserErrEnded, if set, reports whether the closer state error keyed
	// key on S has ended: the question of its close was answered while the
	// daemon runs, or step 1 no longer asks it (Applier.closerErrEnded).
	// Unset, none ends so.
	CloserErrEnded func(key string) bool
	// BranchesNow, if set, returns the key of the branches state error that
	// stands on an issue, and whether its branches were judged
	// (Daemon.branchesNow). Unset, none is judged, so none ends so.
	BranchesNow func(n int) (string, bool)
	// Holds are the open discussion triggers on S after its visit, if S is
	// held, and nil otherwise (Step.holdItemFind).
	Holds []discTrigger
	// OwnerHeld is set when S, held with Holds open, also has an owner hold
	// that stays once they're resolved, as resolveLeave judges it
	// (Applier.resolveHoldsLeft, Step.holdItemFind).
	OwnerHeld bool
	// Blocked is set when S is a human task at needs-human (waitHumanTask)
	// that an open issue blocks, as its visit read them (Daemon.humanBlocked,
	// #287), and unset for any other issue.
	Blocked bool
	// Addendum is the ID of the clean addendum comment on S's story that
	// names S, a follow-up waiting at intake, as the story's snapshot the
	// daemon holds shows it (followUpAddendumOf), at no request, or 0 for
	// none: for a follow-up with no parent, or whose story the daemon
	// doesn't hold or has no clean addendum for it, and for any other
	// issue (Daemon.digestCacheSet).
	Addendum int64
	// PR is S's PR, the pr= of its latest move into pr-open that names
	// one (taskPR), as the poll last listed it, if the App opened it, or
	// nil (Daemon.prOfDigest).
	PR *listedPR
	// Stall is the PR step's wait on S at verifying that stands, as the
	// PR step keeps it in memory, or after a restart the stalled task's
	// item read back from the digest's body (Daemon.prStalled,
	// Daemon.prStallKept), or nil.
	Stall *prStall
	// Snaps are the snapshots the daemon holds, by number, which name the
	// task a story's open round was asked for (waitStoryRounds), or nil.
	Snaps map[int]*github.Snapshot
}

// waitFind returns what on in.S waits on the owner (SPEC §9.4), in no
// set order (waitRank orders them). A closed issue has nothing. Otherwise:
//   - a state error for each open one (openErrors), linked to its comment;
//   - while held for a PR, as a revision dropped it (droppedHeld), a
//     dropped task, when its PR, in.PR, is listed open (SPEC §9.4,
//     §9.6), whatever other item it has. It copies what its hold's
//     comment says of the revision and the PR, names the PR and its
//     title, says how the hold ends, and links the PR (waitDroppedLines).
//     It assigns the issue. The PR's merge or close ends it on the next
//     visit, which a held issue gets on every pass;
//   - while held, a discussion hold, when in.Holds has an open trigger
//     (holdItemOf). An issue held only by owner holds has none: a /hold,
//     or a stage:held set by hand, is the owner's own, and waits on
//     nobody else (SPEC §9.6 lists discussion holds alone);
//   - at spec-review, an approval: of the latest revision, or, with none,
//     of no revision. One that can't be approved yet, for a dirty body, a
//     Hidden revision, a body that no longer has its hash or a type with
//     no approval to planning, says why;
//   - at clarifying, a question round: when the latest transition, looking
//     through a hold the issue went back from (ivHoldLatest), is an
//     interviewer round, or an implementer's or a verifier's
//     (taskRoundMove), with round= and questions= above 0, and no trusted
//     answer has come since (no Inputs). A typed bug or task's move
//     carries neither, so it has no item: its next run comes at once
//     (Interviewer.Pending);
//   - at planning, a question round in the same way, when that latest
//     transition is a planner round (planRoundMove, #253). Its key and
//     rank are an interviewer round's, as the rounds share one numbering;
//   - at plan-review, a plan's approval (#270): of the latest plan
//     revision, or, with no clean one, of none. One that can't be approved
//     yet says why, a reason a line (waitPlanApprovalLines). It's placed
//     in its plan's order (waitPlanOrder);
//   - at needs-human, a human task (#287, SPEC §9.6's row), when it is
//     one (waitHumanTask) and no open issue blocks it (in.Blocked). It
//     links the issue, whose body says what to do (waitHumanLines);
//   - at needs-human, a hand-off, on a task with one waiting
//     (latestHandoff), whatever blocks it. It links the hand-off comment,
//     which says what to do (waitHandoffLines);
//   - at pr-open, a pull request (SPEC §9.4), when its PR, in.PR, is
//     listed open, for a task with no parent: a task in a story's PR is
//     into its story branch, which the App merges, so it has none, and
//     nothing else either while its PR is open. It names the PR and its
//     title, and links the PR
//     (waitPRLines), and assignment assigns the PR, not the issue
//     (waitItem.AssignPR). A PR that merges or closes changes nothing on
//     the issue, so the digest and assignment judge the item again on each
//     pass (Daemon.prItemStands);
//   - at pr-open, a stalled task, when its PR, in.PR, is listed closed,
//     not merged, and its close was handed off already (prClosedKey), as
//     after a stage:pr-open set back by hand: the close moves it no more
//     (stalledClosed). It links the PR, and stands only while the poll
//     lists the PR closed (Daemon.prStallStands);
//   - at verifying, a stalled task, when the pass on its head moved it out
//     of verifying once already, and a later move put it back, as a stage
//     set by hand, or a new head that's a head it verified before, as
//     when the branch is reset to it, on that head (waitStalledRun): the
//     pass moves it no more, and it holds the worker, so nothing else is
//     picked till the owner acts (waitStalledLines). It links the issue.
//     Otherwise, the PR step's wait, in.Stall, when it has one: someone
//     else's open PR from its branch to its base, main or its story
//     branch, which it links when it knows
//     its number, or someone else's tip on its branch (stalledPR,
//     stalledTip). It holds the worker too. After a restart, the item read
//     back from the digest's body stands for it till the PR step judges
//     the task again (Daemon.prStallKept);
//   - at planned, each question round a task asked on its story that
//     waits (waitStoryRounds, storyRoundsOpen), so two tasks that asked
//     before either was answered both have one. Its key and rank are an
//     interviewer round's, as the story's rounds share one numbering. The
//     asking task, at clarifying, has no item of its own: its move
//     carries no questions=;
//   - at planned, a finished story (#278), when the record of its approved
//     plan revision's children stands (waitDoneChildren), whether or not
//     they're closed: the digest and assignment judge that on each pass
//     (Daemon.digestDoneStands). It links the issue;
//   - at intake, a follow-up waiting for its approval (SPEC §10.2), when
//     a 👍 would approve it (followUpApprovable). It links its addendum on
//     its story, in.Addendum, or with none the issue (waitFollowUpLines);
//   - at intake with no stage label, a flag: when the latest triage
//     marker has verdict=ask, as FlagByReaction answers it.
//
// A round's or flag's questions and options are copied from its comment
// (waitQuestions). Its error is openErrors', which with Inputs given has
// none to give today, or a finished epic's plan data that doesn't read
// back (waitDoneChildren).
func waitFind(in waitInput) ([]waitItem, error) {
	s := in.S
	if s.Closed {
		return nil, nil
	}
	is := state.Derive(s, in.AppSlug, in.Dirt.Has)
	var items []waitItem
	add := func(kind waitKind, key string, comment int64, lines []waitLine) {
		items = append(items, waitItemOf(in.Owner, in.Repo, s, kind, key, comment, lines))
	}
	open, err := openErrors(s, is, func() ([]github.Comment, error) { return in.Inputs, nil }, in.CloserErrEnded, in.BranchesNow)
	if err != nil {
		return nil, fmt.Errorf("what waits on %s/%s#%d: %w", in.Owner, in.Repo, s.Number, err)
	}
	for _, e := range open {
		add(waitError, e.Kind+"-"+e.Key, e.Comment, waitErrorLines(s, e))
		items[len(items)-1].Unassigned = closerErrPostedClosed(s, e)
	}
	if _, held := droppedHeld(is); held && in.PR != nil && in.PR.Open {
		// An issue has one such hold at most: its key is dropped-<n>.
		add(waitDropped, "", state.BodyID, waitDroppedLines(s, is, *in.PR))
		it := &items[len(items)-1]
		it.Key, it.Link = fmt.Sprintf("%s-%d", waitKeyPrefix[waitDropped], s.Number), prLink(in.Owner, in.Repo, in.PR.Number)
	}
	handoff, handoffWaits := latestHandoff(s, in.AppSlug, in.Dirt.Has)
	storyRounds := waitStoryRounds(in, is)
	switch {
	case is.Stage == state.Held && len(in.Holds) > 0:
		id, lines := holdItemOf(in, is)
		add(waitHold, id, state.BodyID, lines)
	case is.Stage == state.SpecReview:
		rev, comment, lines := waitApprovalLines(in, is)
		add(waitApproval, strconv.Itoa(rev), comment, lines)
	case (is.Stage == state.Clarifying || is.Stage == state.Planning) && len(in.Inputs) == 0:
		// Through a hold the issue went back from (#185's verify note):
		// after /resume back to clarifying or planning, the round still
		// waits. The round is the stage's own: the interviewer's, the
		// implementer's or the verifier's at clarifying, the planner's at
		// planning (#253).
		isRound := func(m github.Marker) bool { return ivRoundMove(m) || taskRoundMove(m) }
		if is.Stage == state.Planning {
			isRound = planRoundMove
		}
		m := ivHoldLatest(is, true)
		round, rerr := strconv.Atoi(m.Fields["round"])
		n, nerr := strconv.Atoi(m.Fields["questions"])
		if !isRound(m) || rerr != nil || nerr != nil || round < 1 || n < 1 {
			break
		}
		comment := is.TransitionComment
		for _, r := range questionRounds(s, in.AppSlug, in.Dirt.Has, isRound) {
			if r.Number == round {
				comment = r.Comment
			}
		}
		lines := []waitLine{{Text: fmt.Sprintf("Round %d asks %s, and waits for an answer.", round, waitCount(n, "question"))}}
		heading := fmt.Sprintf("### Questions for #%d (round %d)", s.Number, round)
		lines = append(lines, waitQuestions(waitBody(s, comment), heading, n,
			"I couldn't read them back from the round comment, so see it there.")...)
		reply := waitReplyThumb
		if taskRoundMove(m) {
			reply = roundReplyPlain
		}
		lines = append(lines, waitLine{Text: reply})
		add(waitQuestion, strconv.Itoa(round), comment, lines)
	case is.Stage == state.PlanReview:
		rev, comment, lines := waitPlanApprovalLines(in, is)
		add(waitPlanApproval, strconv.Itoa(rev), comment, lines)
		items[len(items)-1].Plan, items[len(items)-1].Index = waitPlanOrder(is.Origin)
	case waitHumanTask(is) && !in.Blocked:
		// An issue has one human task at most: its key is human-<n>.
		add(waitHuman, "", state.BodyID, waitHumanLines(in))
		items[len(items)-1].Key = fmt.Sprintf("%s-%d", waitKeyPrefix[waitHuman], s.Number)
	case handoffWaits:
		add(waitHandoff, strconv.FormatInt(handoff, 10), handoff, waitHandoffLines(s, handoff))
	case is.Stage == state.PROpen && in.PR != nil && in.PR.Open:
		// A task in a story's PR is into its story branch, the App's to
		// merge, so it waits on nobody: no item, and its PR is never
		// assigned (SPEC §7.5, §9.6).
		if s.Parent != 0 {
			break
		}
		// A task has one PR at a time: its key is pr-<n>-<PR number>.
		pr := in.PR.Number
		add(waitPR, strconv.Itoa(pr), state.BodyID, waitPRLines(*in.PR))
		it := &items[len(items)-1]
		it.Link, it.AssignPR = prLink(in.Owner, in.Repo, pr), pr
	case is.Stage == state.PROpen && in.PR != nil && !in.PR.Merged && is.Moved(prClosedKey(*in.PR)):
		// Its close was handed off already, so it moves the task no more.
		pr := in.PR.Number
		st := stall{Why: stalledClosed, PR: pr, Story: s.Parent != 0}
		add(waitStalled, st.key(), state.BodyID, waitStalledLines(st))
		it := &items[len(items)-1]
		it.Link, it.ClosedPR = prLink(in.Owner, in.Repo, pr), pr
	case is.Stage == state.Verifying:
		if st, ok := waitStalledRun(is); ok {
			add(waitStalled, st.key(), state.BodyID, waitStalledLines(st))
			break
		}
		if in.Stall != nil {
			items = append(items, prStallItem(in.Owner, in.Repo, s, *in.Stall))
		}
	case len(storyRounds) > 0:
		for _, r := range storyRounds {
			add(waitQuestion, strconv.Itoa(r.Round), r.Comment, r.Lines)
		}
	case is.Stage == state.Planned:
		children, err := waitDoneChildren(in, is)
		if err != nil {
			return nil, fmt.Errorf("what waits on %s/%s#%d: %w", in.Owner, in.Repo, s.Number, err)
		}
		if children == nil {
			break
		}
		// An issue is one story at most: its key is done-<n>.
		add(waitDone, "", state.BodyID, waitDoneLines(children))
		items[len(items)-1].Key = fmt.Sprintf("%s-%d", waitKeyPrefix[waitDone], s.Number)
		items[len(items)-1].Children = children
		items[len(items)-1].Moved = is.TransitionComment
	case followUpApprovable(s, is):
		// An issue is one follow-up at most: its key is followup-<n>. It
		// links its clean addendum, on its story, if there is one.
		add(waitFollowUp, "", state.BodyID, waitFollowUpLines(in, is))
		it := &items[len(items)-1]
		it.Key = fmt.Sprintf("%s-%d", waitKeyPrefix[waitFollowUp], s.Number)
		if in.Addendum != 0 {
			it.Link, it.Comment = waitLink(in.Owner, in.Repo, s.Parent, in.Addendum), in.Addendum
		}
	case is.Stage == state.Intake && stageOf(s) == "" && is.Triage.Verdict == triageAsk:
		lines := []waitLine{{Text: "Triage flagged this issue: should issuedog handle it?"}}
		heading := fmt.Sprintf("### Should issuedog handle #%d?", s.Number)
		lines = append(lines, waitQuestions(waitBody(s, is.Triage.Comment), heading, 1,
			"I couldn't read the question back from the flag, so see it there.")...)
		lines = append(lines, waitLine{Text: "React 👍 to the flag to take the recommendation, or post `/track` or `/ignore`."})
		add(waitFlag, strconv.FormatInt(is.Triage.Comment, 10), is.Triage.Comment, lines)
	}
	return items, nil
}

// waitStoryRound is an open question round a task asked on a story at
// planned (waitStoryRounds): its round, the round comment and the item's
// lines.
type waitStoryRound struct {
	Round   int
	Comment int64
	Lines   []waitLine
}

// waitStoryRounds returns the open question rounds tasks asked on in.S, a
// story at planned (SPEC §9.4), oldest first: each round that waits
// (storyRoundsOpen), with round=, questions= and task= that read
// (storyRoundRead). Its lines name the round, the stage that asked and the
// task, with its title from in.Snaps (waitAsked), copy the questions
// (waitQuestions), and say a plain reply or a 👍 answers it, as
// StoryAnswerVisit reads either. A reply in words answers the newest open
// round first, so an older round's last line says so. Once a round's
// answer's move is written, it has no item.
func waitStoryRounds(in waitInput, is state.Issue) []waitStoryRound {
	s := in.S
	if is.Stage != state.Planned {
		return nil
	}
	open := storyRoundsOpen(is)
	var rounds []waitStoryRound
	for i, m := range open {
		round, n, task, comment := storyRoundRead(s, in.AppSlug, in.Dirt.Has, m)
		if round == 0 {
			continue
		}
		if comment == 0 {
			comment = is.TransitionComment
		}
		asked := &waitAsked{Round: round, Asker: m.Fields[fieldAsker], Task: task}
		if t := in.Snaps[task]; t != nil {
			asked.Title = t.Title
		}
		lines := []waitLine{{Asked: asked}}
		heading := fmt.Sprintf("### Questions for #%d (round %d)", s.Number, round)
		lines = append(lines, waitQuestions(waitBody(s, comment), heading, n,
			"I couldn't read them back from the round comment, so see it there.")...)
		reply := waitReplyStory
		if i < len(open)-1 {
			reply = fmt.Sprintf(waitReplyStoryOlder, open[len(open)-1].Fields["round"])
		}
		rounds = append(rounds, waitStoryRound{Round: round, Comment: comment, Lines: append(lines, waitLine{Text: reply})})
	}
	return rounds
}

// waitReplyStory ends a story's question item (waitStoryRounds).
const waitReplyStory = "Reply here in plain words, or react 👍 to the round to take the recommended options."

// waitReplyStoryOlder ends the item of a story's round that a newer open
// round, its number given, is answered before by a reply in words.
const waitReplyStoryOlder = "React 👍 to the round to take the recommended options, or reply here in plain words once round %s is answered, as a reply answers that round first."

// waitItemOf is the item of kind on s, keyed <prefix>-<n>-key
// (waitKeyPrefix), linking comment id on s (waitLink), with lines.
func waitItemOf(owner, repo string, s *github.Snapshot, kind waitKind, key string, comment int64, lines []waitLine) waitItem {
	return waitItem{Issue: s.Number, Kind: kind, Key: fmt.Sprintf("%s-%d-%s", waitKeyPrefix[kind], s.Number, key),
		Title: s.Title, Lines: lines, Link: waitLink(owner, repo, s.Number, comment),
		Priority: priority(s), Created: s.CreatedAt, Comment: comment}
}

// waitReplyThumb ends an interviewer's or a planner's round's item, which
// a 👍 on the round comment answers too (SPEC §9.4); a task's round's
// ends with roundReplyPlain.
const waitReplyThumb = "Reply in plain words, or react 👍 to the round comment to take every recommended option."

// waitKeyPrefix starts each kind's key.
var waitKeyPrefix = map[waitKind]string{waitError: "err", waitHold: "hold", waitApproval: "rev", waitQuestion: "q", waitFlag: "flag",
	waitPlanApproval: "plan", waitHuman: "human", waitDone: "done", waitHandoff: "handoff", waitFollowUp: "followup", waitPR: "pr",
	waitStalled: "stalled", waitDropped: "dropped"}

// waitLink is the link to comment id on issue n, or to the issue itself
// when id is state.BodyID: an error in the body (#155's verify).
func waitLink(owner, repo string, n int, id int64) string {
	link := fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, n)
	if id == state.BodyID {
		return link
	}
	return link + "#issuecomment-" + strconv.FormatInt(id, 10)
}

// waitBody returns the body of s's comment id, or "" if s has none, as
// for state.BodyID.
func waitBody(s *github.Snapshot, id int64) string {
	for _, c := range s.Comments {
		if c.ID == id && id != state.BodyID {
			return c.Body
		}
	}
	return ""
}

// waitCount is "1 <noun>" or "<n> <noun>s".
func waitCount(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// waitErrorLines says what the open state error e on s is: its kind and
// key, the lines of its comment's text but its cc line, and how to
// acknowledge it. An error in the body only gets no text from it, since
// the App never posts one there, and a 👍 can't acknowledge it
// (ErrorByReaction).
func waitErrorLines(s *github.Snapshot, e openErr) []waitLine {
	lines := []waitLine{{Text: fmt.Sprintf("State error `%s`, keyed `%s`.", e.Kind, e.Key)}}
	if e.Comment == state.BodyID {
		return append(lines, waitLine{Text: "It's in the issue description, where a 👍 can't acknowledge it, so it ends when its cause is gone."})
	}
	// The App escaped every "<!--" it didn't write, so a line that starts
	// with one is its own marker. Its cc line (section 9) mentioned notify
	// on the issue already, so the digest leaves it out.
	for _, l := range strings.Split(strings.ReplaceAll(waitBody(s, e.Comment), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "<!--") && !holdItemCCRE.MatchString(l) {
			lines = append(lines, waitLine{Text: l, Copied: true})
		}
	}
	return append(lines, waitLine{Text: "React 👍 to the error comment to acknowledge it."})
}

// waitApprovalLines returns the spec's approval at spec-review: the latest
// spec revision's number, or 0 with none, the comment to link (the revision's,
// or else the transition's), and its lines. The reasons it can't be
// approved yet are ApproveCommand's and approve's, in their order, without
// the login of who made the body dirty, which isn't the App's text, and,
// for a type that can't be at spec-review, Transition's hold-back.
func waitApprovalLines(in waitInput, is state.Issue) (int, int64, []waitLine) {
	s := in.S
	latest, ok := state.LatestRevision(s, in.AppSlug, state.SpecRevision, in.Dirt.Has)
	lines := []waitLine{{Text: "The spec waits for review, with no revision to approve yet."}}
	comment := is.TransitionComment
	var why []string
	if ok {
		lines[0].Text = fmt.Sprintf("Revision %d of the spec, `%s`, waits for approval.", latest.Rev, latest.Hash)
		comment = latest.Comment
	}
	if in.Dirt.Has(state.BodyID) {
		why = append(why, "the issue description has an edit that wasn't approved (see the note on it)")
	}
	switch {
	case !ok:
	case latest.Hidden:
		why = append(why, fmt.Sprintf("a comment of mine after revision %d was edited without approval or deleted, so it may hide a newer revision", latest.Rev))
	case state.BodyHash(s.Body) != latest.Hash:
		why = append(why, fmt.Sprintf("the issue description changed after revision %d, so it no longer matches `%s`", latest.Rev, latest.Hash))
	}
	why = append(why, waitTypeWhy(s, is, state.Planning, state.TriggerSpecApproved)...)
	for _, w := range why {
		lines = append(lines, waitLine{Text: "It can't be approved yet: " + w + "."})
	}
	if ok && len(why) == 0 {
		lines = append(lines, waitLine{Text: "React 👍 to the revision comment, or post `/approve`, to approve it."})
	}
	return latest.Rev, comment, append(lines, waitLine{Text: "Post `/revise <notes>`, or any other comment, to send it back."})
}

// waitTypeWhy says why is's type keeps an approval at its stage, a review
// stage, from moving it on to next on trigger, or nothing. A type change
// that stands is the cause (typeErrStands): Transition holds the 👍's move
// back, and the type error, listed beside the approval, says what to do
// (#156's verify). Else the type may not say what kind of issue it is, or
// its kind may have no move on to next.
func waitTypeWhy(s *github.Snapshot, is state.Issue, next state.Stage, trigger state.Trigger) []string {
	if typeErrStands(s, is) {
		return []string{fmt.Sprintf("its type doesn't fit `%s`, so a 👍 is held back until the type changes (see the type error)", is.Stage)}
	}
	class, err := state.ClassOf(is.Item)
	if err != nil {
		return []string{"I can't tell what kind of issue this is from its type"}
	}
	if _, err := state.Lookup(is.Stage, next, class, trigger); err != nil {
		return []string{fmt.Sprintf("an issue of its type doesn't go on to `%s` on approval", next)}
	}
	return nil
}

// waitPlanApprovalLines returns the plan's approval at plan-review (#270):
// the latest plan revision's number, or 0 with no clean one, the comment
// to link (the plan comment, or else the transition's), and its lines.
// The reasons it can't be approved yet are state.PlanApproval's, in its
// order, then the type's, as at spec-review (waitTypeWhy). A plan that
// can't be approved as it stands, with no clean revision, a hidden one or
// one whose comment changed, needs a new plan, which only a planner run
// posts: the daemon doesn't repost one (SPEC §7.4). So the last line
// says that sending it back gets one. A dirty body stays dirty through a
// new plan, as nothing at planning or plan-review rewrites it (SPEC
// §7.4), so then the last line says instead what clears it, as /approve's
// rejection does (planDirtyClears, #331): moving the issue to clarifying,
// where the interviewer's new spec replaces the edit, and then a new plan,
// which also stands in for the new plan the other reasons need. For a
// story with a parent, which the interviewer never rewrites (SPEC §9.1),
// it's an approved revision of the parent's plan that changes the story,
// which rewrites its body and sends it back to planning (SPEC §6.4, #525),
// named as planDirtyParent names it, with its repo if that isn't this one.
// The App plans only this repo's issues, so for a parent in another repo
// it says that plan can't be revised from here instead (#638).
func waitPlanApprovalLines(in waitInput, is state.Issue) (int, int64, []waitLine) {
	s := in.S
	latest, reasons := state.PlanApproval(s, in.AppSlug, in.Dirt.Has)
	lines := []waitLine{{Text: "The plan waits for review, with no clean revision to approve."}}
	comment := is.TransitionComment
	if latest.Comment != 0 {
		lines[0].Text = fmt.Sprintf("Revision %d of the plan, `%s`, waits for approval.", latest.Rev, latest.Hash)
		comment = latest.Comment
	}
	var why []string
	renew := false // only a new plan can be approved
	dirty := false // only a new spec, then a new plan, can be approved
	for _, r := range reasons {
		switch r {
		case state.PlanNoRevision:
			// The only plan comment may have been made dirty or deleted,
			// not just never posted (#267's verify).
			why = append(why, "there's no clean plan revision to approve: none was posted, or it was edited without approval or deleted")
			renew = true
		case state.PlanHidden:
			why = append(why, fmt.Sprintf("a comment of mine after plan revision %d was edited without approval or deleted, so it may hide a newer revision", latest.Rev))
			renew = true
		case state.PlanChanged:
			why = append(why, fmt.Sprintf("the comment of plan revision %d changed after it was posted, so it no longer matches `%s`", latest.Rev, latest.Hash))
			renew = true
		case state.PlanBodyDirty:
			why = append(why, "the issue description has an edit that wasn't approved (see the note on it)")
			dirty = true
		}
	}
	why = append(why, waitTypeWhy(s, is, state.Planned, state.TriggerPlanApproved)...)
	for _, w := range why {
		lines = append(lines, waitLine{Text: "It can't be approved yet: " + w + "."})
	}
	if len(why) == 0 {
		lines = append(lines, waitLine{Text: "React 👍 to the plan comment, or post `/approve`, to approve it."})
	}
	back := "Post `/revise <notes>`, or any other comment, to send it back."
	switch p := planDirtyParent(s, is.Item); {
	case dirty && p.elsewhere:
		back = fmt.Sprintf("The description is its item of %s's plan, which can't be revised from here, as it's in another repo. "+
			"Sending the plan back won't clear the edit.", p.ref)
	case dirty && p.ref != "":
		back = fmt.Sprintf("Get a revision of %s's plan that changes the issue to clear the edit, as by moving %s to `stage:planning`: "+
			"once that's approved, it rewrites the description, which replaces the edit, and then the issue gets a new plan. "+
			"Sending the plan back won't clear it.", p.ref, p.ref)
	case dirty:
		back = "Move the issue to `stage:clarifying` to clear the edit: that gets a new spec from the interviewer, " +
			"which replaces it, and then a new plan. Sending the plan back won't clear it."
	case renew:
		back = "Post `/revise <notes>`, or any other comment, to send it back and get a new plan."
	}
	return latest.Rev, comment, append(lines, waitLine{Text: back})
}

// waitHumanTask reports whether is is a human task at needs-human (SPEC
// §9.3): a task from a plan whose clean origin marker has human=1
// (state.ClassHumanTask). A task at needs-human after a hand-off isn't one:
// its item is a hand-off's (latestHandoff, waitHandoffLines).
func waitHumanTask(is state.Issue) bool {
	class, err := state.ClassOf(is.Item)
	return is.Stage == state.NeedsHuman && err == nil && class == state.ClassHumanTask
}

// waitHumanLines returns a human task's lines (#287): that it waits, then
// its Kind, when its body has one, and its Goal and "Done when", copied
// from its body (waitLine.Copied), and last how to finish it. They're
// copied only from the App's clean body: the App's, not dirty, and
// edited last by the App or by nobody. That's
// the body Derive reads the origin marker from, so today a human task's
// body is always one, but once the marker can be read from a comment
// (SPEC §5, Where it's read; #195), a body someone else edited isn't the
// App's text. Then, or with either field not found, as for a format that
// has changed, a line says to see the issue instead. Each field is the
// first line that starts with its bold name, as humanBody writes them
// (#284): no line above "Done when" starts so, as each field is one line,
// steps are numbered and links are bullets (waitFields). A body with no
// Kind line, as one filed before kinds, shows no Kind line, and the rest
// as before. A check's "Done when" is copied without humanDoneTail, which
// says to react on "this issue": in the digest that's the digest, and the
// last line says how to finish.
func waitHumanLines(in waitInput) []waitLine {
	s := in.S
	lines := []waitLine{{Text: "A human task waits for you."}}
	var goal, kind, done string
	if e := s.BodyEdit; state.IsApp(s.Author, in.AppSlug) && !in.Dirt.Has(state.BodyID) && (e.At.IsZero() || state.IsApp(e.By, in.AppSlug)) {
		goal, kind, done = waitFields(s.Body)
		done = strings.TrimSpace(strings.TrimSuffix(done, humanDoneTail))
	}
	if goal != "" && done != "" {
		lines = append(lines, waitFieldLines(goal, kind, done)...)
	} else {
		lines = append(lines, waitLine{Text: "See the issue for what to do."})
	}
	return append(lines, waitLine{Text: "When it's done, reply `/done` or react 👍 to the issue."})
}

// waitFields returns the Goal, Kind and "Done when" of body, a human
// task's or a hand-off's, as humanFields writes them: each the first line
// that starts with its bold name, after it, trimmed, or "" if there's
// none. The Kind line follows the Goal line, so a hand-off's fields read
// from its last Goal line on hold it too.
func waitFields(body string) (goal, kind, done string) {
	for _, l := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if v, ok := strings.CutPrefix(l, "**Goal:** "); ok && goal == "" {
			goal = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(l, "**Kind:** "); ok && kind == "" {
			kind = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(l, "**Done when:** "); ok && done == "" {
			done = strings.TrimSpace(v)
		}
	}
	return goal, kind, done
}

// waitFieldLines are a human task's or a hand-off's fields as copied lines
// (waitLine.Copied): its Kind, when it has one, then its Goal and "Done
// when".
func waitFieldLines(goal, kind, done string) []waitLine {
	var lines []waitLine
	if kind != "" {
		lines = append(lines, waitLine{Text: "Kind: " + kind, Copied: true})
	}
	return append(lines, waitLine{Text: "Goal: " + goal, Copied: true}, waitLine{Text: "Done when: " + done, Copied: true})
}

// waitHandoffLines returns the lines of the hand-off in comment id on s
// (SPEC §9.4): that it waits, and why, then its Kind, when the comment
// has one, and its Goal and "Done when", copied from the comment
// (waitLine.Copied, waitFields), and last how to finish it. A hand-off
// with no Kind line, as one posted before kinds, shows none. The comment
// is the App's and clean, as latestHandoff found it. Why it waits is the implementer's need of an owner action, or the
// task's round of attempts failing (SPEC §8.3): for the attempt cap's
// hand-off at in-progress (capHandoffMove), the last a run that failed,
// whose cause the hand-off gives, but only when it does
// (capHandoffSaysWhy), as one whose last attempt was findings, below a
// loop.max_attempts lowered since, or from a lease written before the
// cause was kept, says nothing of the last attempt; and for the verify
// cap's (verifyCapMove), the last a head that failed verify, whose
// findings the hand-off gives. The findings come before the
// fields, and may hold a line like a field's in a fence, so for that
// hand-off the fields are read from its last Goal line on. Or it's the
// verifier's runs on the task's head failing (verifierCapMove), whose
// hand-off always says why. Or it's the verifier passing a head that
// changes nothing on main, or for a task in a story, on its story branch,
// so it gets no PR (nothingHandoffMove), which verifyCapMove leaves out,
// though both are keyed run=: such a head closes its task now
// (prNothingMove), so only a task handed off for one before that change
// waits on this hand-off. Or it's a head
// someone else pushed failing rule 2 (personRule2Move), which verifyCapMove
// leaves out, though both are keyed event=v: its hand-off names the paths
// before its fields, so they're read from its last Goal line on, as for
// the verify cap's. For both, the Kind line follows the Goal line, so
// it's read from there too. With either field not found, as for a format
// that has changed, a line says to see the hand-off instead. Or it's the task's PR, closed without merging, or
// reopened after a close by someone who isn't trusted (prClosedMove,
// prClosedByReopen), or merged into its story branch by someone who isn't
// trusted (mergedHandoffMove), whose last line says closing the issue
// accepts the merge. The last line says how to end it, as the hand-off
// does: for a head that changes nothing, that /done or a 👍 is for a
// change, and closing the issue for none, as that hand-off's own last
// line says, so a 👍
// out of habit isn't taken for a yes; for the PR's, that reopening it, or
// closing and reopening it for an untrusted reopen, sends the task back to
// pr-open, /done or a 👍 starts a new round, or the issue can be closed.
func waitHandoffLines(s *github.Snapshot, id int64) []waitLine {
	body := waitBody(s, id)
	fields := body
	why := "the implementer needs an action only you can do."
	finish := "When it's done, reply `/done` on the issue or react 👍 to the hand-off."
	switch markers := github.ParseMarkers(body); {
	case slices.ContainsFunc(markers, capHandoffMove) && capHandoffSaysWhy(body):
		why = "the task's `loop.max_attempts` attempts in its round failed, the last a failed implementer run, and the hand-off says why."
	case slices.ContainsFunc(markers, capHandoffMove):
		why = "the task's `loop.max_attempts` attempts in its round failed."
	case slices.ContainsFunc(markers, nothingHandoffMove):
		on := "`main`"
		if s.Parent != 0 {
			on = "its story branch"
		}
		why = "the verifier passed a head that changes nothing on " + on + ", so it gets no PR."
		finish = "If something needs to change, reply `/done` on the issue or react 👍 to the hand-off, and the task goes back to `ready`. If not, close the issue."
	case slices.ContainsFunc(markers, personRule2Move):
		why = "a head someone else pushed to the task's branch changes a protected path, so it fails rule 2, and the hand-off names the paths."
		if i := strings.LastIndex(body, "\n**Goal:** "); i >= 0 {
			fields = body[i+1:]
		}
	case slices.ContainsFunc(markers, verifyCapMove):
		why = "the task's `loop.max_attempts` attempts in its round failed, the last at verify, and the hand-off has the findings."
		if i := strings.LastIndex(body, "\n**Goal:** "); i >= 0 {
			fields = body[i+1:]
		}
	case slices.ContainsFunc(markers, verifierCapMove):
		why = "the verifier's runs on this head failed, and the hand-off says why."
	case slices.ContainsFunc(markers, mergedHandoffMove):
		why = "the task's PR was merged into its story branch by someone who isn't trusted."
		finish = "Close the issue to accept the merge, or reply `/done` on the issue or react 👍 to the hand-off for a new round."
	case slices.ContainsFunc(markers, func(m github.Marker) bool { return prClosedMove(m) && prClosedByReopen(m) }):
		why = "the task's PR was reopened after a close by someone who isn't trusted."
		finish = "Close and reopen the PR yourself to send the task back to `pr-open`, or reply `/done` on the issue or react 👍 to the hand-off for a new round, or close the issue."
	case slices.ContainsFunc(markers, prClosedMove):
		why = "the task's PR was closed without merging."
		finish = "Reopen the PR to send the task back to `pr-open`, or reply `/done` on the issue or react 👍 to the hand-off for a new round, or close the issue."
	}
	lines := []waitLine{{Text: "A hand-off waits for you: " + why}}
	if goal, kind, done := waitFields(fields); goal != "" && done != "" {
		lines = append(lines, waitFieldLines(goal, kind, done)...)
	} else {
		lines = append(lines, waitLine{Text: "See the hand-off for what to do."})
	}
	return append(lines, waitLine{Text: finish})
}

// waitPRLines returns the lines of a pull request item (SPEC §9.4) for
// p, a task's PR the poll lists open: the PR and its title, raw
// (waitLine.PR), then that it waits for the owner's review, that merging
// it closes the task, and that closing it hands the task back to the
// owner.
func waitPRLines(p listedPR) []waitLine {
	return []waitLine{
		{Text: p.Title, PR: p.Number},
		{Text: "It waits for your review. Merging it closes this task, and closing it without merging hands the task back to you."},
	}
}

// stallWhy is why a task is stalled (SPEC §9.4's Stalled task).
type stallWhy int

const (
	// stalledMoved: at verifying, the pass on its head moved it out of
	// verifying once already, and it's back since (waitStalledRun).
	stalledMoved stallWhy = iota
	// stalledPR: at verifying, someone else's open PR from its branch to
	// main stands, so GitHub won't open the task's (Runs.prExistsWait).
	stalledPR
	// stalledTip: at verifying, its branch's tip is someone else's
	// commits, which the PR step pushes nothing over (prPushOK).
	stalledTip
	// stalledClosed: at pr-open, its PR is listed closed, and its close
	// was handed off already, so it moves the task no more (prJudgeOpen).
	stalledClosed
)

// stall is a stalled task's wait (SPEC §9.4), what its item's key and
// lines say. Its fields are an App marker's run ID and stage, commit SHAs
// and numbers alone, so its lines are the App's words.
type stall struct {
	Why stallWhy
	// Run is the run of the pass on the task's head, which keys the item,
	// for every reason but stalledClosed.
	Run string
	// To is the stage that pass moved the task to once already, and
	// Reset is set when a new head put it back at verifying on that
	// pass's head, as when the branch is reset to a head it verified
	// before (stalledMoved).
	To    state.Stage
	Reset bool
	// Head is the task's head, the pass's (stalledMoved, stalledTip), and
	// Tip its branch's tip, someone else's commits (stalledTip).
	Head, Tip string
	// PR is someone else's open PR from the task's branch, or 0 when the
	// listing the PR step read didn't show it, and Base that PR's base,
	// the task's PR's, main or its story branch (stalledPR), or PR is the
	// task's own PR, listed closed (stalledClosed), and Story is set when
	// that task is in a story, so its PR is into its story branch, which
	// the App merges.
	PR    int
	Base  string
	Story bool
}

// key is st's item's key after stalled-<n>-: the pass's run, or for a
// closed PR, pr<PR number> (SPEC §9.4).
func (st stall) key() string {
	if st.Why == stalledClosed {
		return "pr" + strconv.Itoa(st.PR)
	}
	return st.Run
}

// waitStalledRun reports whether task is, at verifying, is stalled there
// (SPEC §9.4): its latest clean pass of the verifier's on its head, the
// head= of its latest move into verifying that names one (stalledHead),
// or with none named, on any head, has moved it out of verifying once
// already, by the move keyed by the pass's run (prMove, prNothingMove),
// and it's back since. That key moves it once (SPEC §5.2), so the PR step
// waits (prWant), and the task holds the worker, so nothing else is
// picked. It returns the stall, stalledMoved, with the pass's run, the
// stage that move went to and the head, and whether the move that put it
// back is a new head's (personHead), as when the branch is reset to a
// head it verified before, which the markers alone tell.
func waitStalledRun(is state.Issue) (stall, bool) {
	if is.Stage != state.Verifying {
		return stall{}, false
	}
	head, run := stalledHead(is), ""
	for _, m := range is.Markers {
		if m.Kind == verifyKind && m.Fields["verdict"] == verdictPass && m.Fields["head"] != "" && (head == "" || m.Fields["head"] == head) {
			run = m.Fields["run"]
		}
	}
	if run == "" {
		return stall{}, false
	}
	var to state.Stage
	for _, m := range is.Markers {
		if m.Kind == "transition" && m.Fields["run"] == run && state.Stage(m.Fields["from"]) == state.Verifying {
			to = state.Stage(m.Fields["to"])
		}
	}
	return stall{Why: stalledMoved, Run: run, To: to, Head: head, Reset: head != "" && personHead(is)}, to != ""
}

// stalledHead is the head= of task is's latest move into verifying that
// names one. A move by hand, or out of held or an interview, names none,
// so it looks through to the head the task's round is on: a pass on an
// earlier round's head never stalls a task on a later one.
func stalledHead(is state.Issue) string {
	head := ""
	for _, m := range is.Markers {
		if m.Kind == "transition" && state.Stage(m.Fields["to"]) == state.Verifying && m.Fields["head"] != "" {
			head = m.Fields["head"]
		}
	}
	return head
}

// waitStalledLines are a stalled task's lines (SPEC §9.4), for st: why it
// waits, and at verifying that it holds the worker, then what the owner
// can do. Every line is this file's own words, with only a run ID from an
// App marker, stage names, commit SHAs and numbers in them.
//   - stalledMoved: the pass of st.Run moved it out of verifying, to
//     st.To, once already, so it moves it no more, after a stage set by
//     hand, or with st.Reset, after its branch was put back at the pass's
//     head. At pr-open: set stage:pr-open back to wait on its PR, or
//     stage:ready for a new round. At closed, as a head that changes
//     nothing closes its task (prNothingMove), or at needs-human, as its
//     hand-off did before that, a stage set back by hand has no hand-off
//     to answer, so: close the issue if nothing needs to change, or set
//     stage:ready for a new round. A pushed head isn't
//     one of them: it moves nothing at verifying, as step 2 judges a
//     task's branch only at pr-open (SPEC §7.2).
//   - stalledPR: someone else's open PR from its branch to st.Base, main
//     or its story branch, stands, so GitHub won't open the task's: close
//     that PR, and the PR step opens the task's once a poll lists it
//     closed, or set stage:ready. A story branch's name, which an admin
//     may have chosen, is a code span with its markers escaped
//     (checkCode).
//   - stalledTip: its branch is at someone else's commits, not in its
//     head's history, so nothing is pushed over them: reset the branch to
//     a commit in the head's history, and the PR step pushes the head, or
//     set stage:ready.
//   - stalledClosed: at pr-open, its PR is closed, and its close was
//     handed off already, as after a stage:pr-open set back by hand, so
//     the close moves it no more: reopen the PR to wait on its review, or
//     with st.Story, for the App's merge into its story branch, or
//     set stage:ready for a new round, or close the issue. /done finishes
//     only a hand-off waiting at needs-human, and the task has none here.
func waitStalledLines(st stall) []waitLine {
	holds := "It holds the worker, so no other task is picked."
	ready := fmt.Sprintf("set `stage:%s` for a new round", state.Ready)
	readyFree := fmt.Sprintf("set `stage:%s` to free the worker for a new round", state.Ready)
	switch st.Why {
	case stalledPR:
		pr, closeIt := "someone else's open PR", "Close that PR"
		if st.PR > 0 {
			pr, closeIt = fmt.Sprintf("someone else's open PR #%d", st.PR), fmt.Sprintf("Close PR #%d", st.PR)
		}
		base := st.Base
		if base == "" {
			base = prBase
		}
		return []waitLine{
			{Text: fmt.Sprintf("This task's head passed, but %s from its branch to %s stands, so GitHub won't open the task's, and it waits at `%s`. %s",
				pr, checkCode(base), state.Verifying, holds)},
			{Text: fmt.Sprintf("%s, and the task's opens once a poll lists it closed; or %s, though its next head waits here again while that PR is open.", closeIt, readyFree)},
		}
	case stalledTip:
		return []waitLine{
			{Text: fmt.Sprintf("This task's head `%s` passed, but its branch is at `%s`, which isn't in the head's history and no App marker names, so it's someone else's commits: nothing is pushed over them, and it waits at `%s`. %s",
				st.Head, st.Tip, state.Verifying, holds)},
			{Text: fmt.Sprintf("Reset the branch to a commit in `%s`'s history, and the head is pushed and its PR opened; or %s, though its next head waits here again while the branch is at those commits.", st.Head, readyFree)},
		}
	case stalledClosed:
		reopenWaits := "to wait on its review"
		if st.Story {
			reopenWaits = "for the App to merge it into the story branch once it's checked"
		}
		return []waitLine{
			{Text: fmt.Sprintf("This task is at `%s`, but its PR #%d is closed, and its close was handed off already, so the close moves it no more.",
				state.PROpen, st.PR)},
			{Text: fmt.Sprintf("Reopen PR #%d %s, or %s, or close this issue.", st.PR, reopenWaits, ready)},
		}
	}
	act := fmt.Sprintf("Set `stage:%s` back to wait on its PR, or %s.", st.To, ready)
	if st.To != state.PROpen {
		act = fmt.Sprintf("Close this issue if nothing needs to change, or %s.", ready)
	}
	why := fmt.Sprintf("This task is back at `%s`, but its pass, run `%s`, moved it to `%s` once already, so the pass moves it no more.",
		state.Verifying, st.Run, st.To)
	if st.Reset {
		why = fmt.Sprintf("This task's branch was put back at `%s`, a head it verified before, so it's back at `%s`, but its pass there, run `%s`, moved it to `%s` once already, so the pass moves it no more.",
			st.Head, state.Verifying, st.Run, st.To)
	}
	return []waitLine{{Text: why + " " + holds}, {Text: act}}
}

// waitDroppedLines are the lines of the item of s, in state is, a task
// held for p, its PR the poll lists open, as a revision dropped it (SPEC
// §9.4): the first paragraph of its hold's comment, which names the
// revision and the PR and links the plan (droppedHoldText), copied from
// the App's clean comment, or with none, that a revision dropped it; then
// the PR and its title, raw (waitLine.PR); then that the owner's merge of
// the PR into the story branch closes it as completed, as a dropped task
// with a PR is in a story (SPEC §7.5), and closing the PR as not planned,
// or the owner can close it, and that /resume doesn't end the hold.
func waitDroppedLines(s *github.Snapshot, is state.Issue, p listedPR) []waitLine {
	first := waitLine{Text: "A plan's revision dropped this task while its PR is open, so it's on hold. See the issue for the revision."}
	for i := len(is.Markers) - 1; i >= 0; i-- {
		if m := is.Markers[i]; m.Kind != "transition" || state.Stage(m.Fields["to"]) != state.Held || !droppedHold(m) {
			continue
		}
		if id, ok := is.MarkerComment(i); ok {
			if text, _, _ := strings.Cut(strings.ReplaceAll(waitBody(s, id), "\r\n", "\n"), "\n\n"); strings.HasPrefix(text, "On hold, not closed, ") {
				first = waitLine{Text: text, Copied: true}
			}
		}
		break
	}
	return []waitLine{
		first,
		{Text: p.Title, PR: p.Number},
		{Text: "Merge the PR into the story branch, and I close this task as completed; close the PR, and I close the task as not planned; or close the task yourself. `/resume` doesn't end this hold."},
	}
}

// waitFollowUpLines returns the lines of a follow-up waiting at intake for
// its approval (SPEC §9.4, §10.2), whose state is is: that it waits, naming
// the issue whose verify found it, from its origin marker, then how to
// approve it, and that closing it drops it. A 👍 on its addendum approves
// it only on a clean one on its story (FollowUpByReaction), in.Addendum,
// which the item then links. With none, the lines name only a 👍 on the
// issue, which the item links. Every line is this file's own words, with
// only numbers in them.
func waitFollowUpLines(in waitInput, is state.Issue) []waitLine {
	approve := "React 👍 to the issue to approve it, and it goes to `ready`."
	if in.Addendum != 0 {
		approve = fmt.Sprintf("React 👍 to its addendum on #%d, or to the issue, to approve it, and it goes to `ready`.", in.S.Parent)
	}
	return []waitLine{
		{Text: fmt.Sprintf("A follow-up the verifier found on #%d waits for your approval.", is.Origin.Verify)},
		{Text: approve},
		{Text: "Close the issue to drop it."},
	}
}

// waitDoneChildren returns the children of in.S, an issue at planned
// with state is, for its finished story's item (#278, SPEC §9.4, Finished
// story): those the clean record of its approved plan revision's children
// names (state.CreatedRecord, #277), in its order. That's for a story, or
// an epic whose approved plan is a plan of tasks, which acts as its own
// story (SPEC §4). It's nil for an epic planned into stories, an issue of
// any other type, or one with no approved plan revision or no record of it
// yet, as while its children are still being created. Only an epic's plan
// data is read back, and data that doesn't read back is an error. The
// reading is epicCloseChildren's, which an epic planned into stories
// closes by (#251).
func waitDoneChildren(in waitInput, is state.Issue) ([]int, error) {
	children, stories, err := epicCloseChildren(in.S, in.AppSlug, in.Dirt.Has, is)
	if err != nil {
		return nil, fmt.Errorf("a finished epic's plan: %w", err)
	}
	if stories {
		return nil, nil
	}
	return children, nil
}

// waitDoneLines are a finished story's lines (#278): that it waits for
// story verification, then the children its record names, or that its
// record names none, as after a revision that drops every child.
func waitDoneLines(children []int) []waitLine {
	refs := make([]string, len(children))
	for i, c := range children {
		refs[i] = "#" + strconv.Itoa(c)
	}
	those := "Its children: " + strings.Join(refs, ", ") + "."
	if len(children) == 0 { // a revision left none (state.CreatedNone, #297)
		those = "Its plan's latest revision left it no children."
	}
	return []waitLine{
		{Text: "Every child of this story is closed, so it waits for story verification, which runs by hand for now. Close it once that passes."},
		{Text: those},
	}
}

// waitPlanItemRE is a plan item's ID, as the planner's schema has it: S
// for a story or T for a task, then its number in the plan, from 1.
var waitPlanItemRE = regexp.MustCompile(`^[ST]([1-9][0-9]{0,8})$`)

// waitPlanOrder returns the plan and item index of a plan's approval on
// an issue with origin o (waitItem.Plan, waitItem.Index): o's plan, and
// its item's number. With no origin, or an item ID that isn't a plan
// item's, it's 0 and 0, and the item ranks alone.
func waitPlanOrder(o state.Origin) (int, int) {
	m := waitPlanItemRE.FindStringSubmatch(o.Item)
	if o.Plan == 0 || m == nil {
		return 0, 0
	}
	// At most 9 digits, so it always fits.
	index, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, 0
	}
	return o.Plan, index
}

// holdItemTrigger is one open discussion trigger on a hold item's issue
// (waitLine.Hold). Its Trigger's By, Of and Title are raw, and
// digestRenderHold escapes them. Link and How are the App's.
type holdItemTrigger struct {
	Trigger discTrigger
	// Link is where to see the trigger and resolve it: its notice, if a
	// clean one names it; else the comment it is; else the comment that
	// records it (discRecords), as for a trigger known from its record
	// alone (discTrigger.FromRecord); else the content it edited; else the
	// issue.
	Link string
	// How says how a code owner resolves it (holdItemOf).
	How string
	// Mentioned is set when an App comment that mentions notify names it
	// (SPEC §9.4, Announcing new items): a clean App marker records its
	// key (discRecords), the hold's transition or a notice, in a comment
	// with a cc line (holdItemCCRE), as the hold's comment and each notice
	// end in one (SPEC §6.4). A comment trigger on an issue held already
	// has no record, as a discussion hold on a held issue writes no hold
	// marker (SPEC §6.4), nor has a trigger whose notice discLost held
	// back on an issue held already, nor one whose record is in content
	// made dirty or deleted since, so none of those is mentioned. The
	// trigger whose hold moved the issue into held is mentioned, notice or
	// not: the hold's transition marker records it, as event=, in a
	// comment with a cc line. Nor is one recorded while notify was empty
	// mentioned, whose comment has no cc line: that mentioned nobody.
	Mentioned bool
}

// holdItemCCRE finds a cc line that mentions someone, as ccLines writes
// it: "cc @" at the start of a line, then a login. Text the App didn't
// write can't make one: it's inline'd onto the line of the App's own words
// (discWhat), and a mention in it is defused, with a zero-width space
// after its "@".
var holdItemCCRE = regexp.MustCompile(`(?m)^cc @[^\s\x{200b}]`)

// ccLineIn reports whether body has a cc line (holdItemCCRE) outside a
// fence, as block keeps them (fenceRE): a line inside one is code, which
// GitHub never mentions on and defuse leaves alone (#1177). open is the
// fence body ends inside, if any, which a line appended to body has to
// close first.
func ccLineIn(body string) (found bool, open string) {
	for _, line := range strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(body), "\n") {
		switch {
		case open != "":
			if closesFence(line, open) {
				open = ""
			}
		case fenceRE.MatchString(line):
			m := fenceRE.FindStringSubmatch(line)
			open = m[1] + m[2]
		case holdItemCCRE.MatchString(line):
			found = true
		}
	}
	return found, open
}

// holdItemOf returns the hold item of in.S, which is held with in.Holds
// open, oldest first (#192): the id its key ends in, and its lines.
//
// The key is hold-<n>-<hold marker id>, where the id names the transition
// marker that moved the issue into held, whatever hold it was
// (holdItemMarkerID): the first hold wins (SPEC §6.4), so that marker
// stands while the issue is held, and a discussion hold on an issue held
// already writes none. So the key stays the same from pass to pass, and
// while triggers come and go under one hold, as when the oldest is
// resolved or a comment trigger is deleted, and a hold after a move out of
// held has a key of its own, as its marker has a key of its own (SPEC
// §5.2). Only a marker with no key, which the App doesn't write, falls
// back to the oldest open trigger's key, which changes as that trigger
// goes. Which triggers to announce isn't the key's job: see waitItem.news.
//
// The lines say the issue is held for discussion, from where, and how
// many triggers are open; then one line for each (waitLine.Hold), with a
// link and how it's resolved; then, with an owner hold that stays
// (in.OwnerHeld), that the issue stays held after them until that ends;
// and last, that /resume accepts every trigger. How each is resolved
// follows SPEC §6.4's notices and its rules for resolving a hold, as #188
// resolves them (resolve.go):
//   - a comment: a code owner's 👍 on it approves it, and their later
//     comment counters it, but a /hold or a /resume, which counter nothing
//     (resolver.comment). One known from its record alone is gone, so only
//     a counter is left;
//   - any other kind resolveByNotice allows: a code owner's 👍 on its
//     notice, the clean App comment with its notice marker, which may be
//     the hold's own;
//   - one that edited or deleted what may have been the App's content
//     (resolveHitsApp), notice or not, or one with no clean notice,
//     deleted, made dirty or held back (discLost): only /resume on the
//     issue.
func holdItemOf(in waitInput, is state.Issue) (string, []waitLine) {
	s := in.S
	id := in.Holds[0].Key
	if hs := is.HeldStack.Holds; len(hs) > 0 && holdItemMarkerID(hs[0]) != "" {
		id = holdItemMarkerID(hs[0])
	}
	records := discRecords(s, in.AppSlug, in.Dirt.Has)
	period := resolvePeriodOf(s, in.AppSlug, in.Dirt.Has)
	notices := map[string]int64{}
	discMarkers(s, in.AppSlug, in.Dirt.Has, func(c int64, _ time.Time, m github.Marker) {
		if k := m.Fields["key"]; m.Kind == "notice" && k != "" {
			if _, seen := notices[k]; !seen {
				notices[k] = c
			}
		}
	})
	link := func(c int64) string { return waitLink(in.Owner, in.Repo, s.Number, c) }
	from := ""
	if at := is.HeldStack.At; at.Open() && at != state.Held {
		from = fmt.Sprintf(", from `%s`", at)
	}
	lines := []waitLine{{Text: fmt.Sprintf("On hold for discussion%s, with %s that only a code owner can resolve.", from,
		waitCount(len(in.Holds), "open trigger"))}}
	for _, tr := range in.Holds {
		h := &holdItemTrigger{Trigger: tr}
		rec, recorded := records[tr.Key]
		h.Mentioned = recorded && holdItemCCRE.MatchString(waitBody(s, rec))
		notice, noticed := notices[tr.Key]
		switch {
		case tr.Kind == discComment && !tr.FromRecord:
			h.Link, h.How = link(tr.ID), "A code owner's 👍 on the comment approves it, and any later comment of theirs here, other than `/hold` or `/resume`, counters it."
		case tr.Kind == discComment:
			h.Link, h.How = link(rec), "A later comment by a code owner here, other than `/hold` or `/resume`, counters it."
		case noticed && resolveByNotice(tr, s, in.AppSlug, period.at):
			h.Link, h.How = link(notice), "A code owner's 👍 on its notice accepts it."
		default:
			h.Link, h.How = link(state.BodyID), "It has no clean notice, as one may have been deleted or edited, so only `/resume` here accepts it."
			switch {
			case resolveHitsApp(tr, s, in.AppSlug, period.at):
				h.How = "It edited or deleted what may have been the App's record or a code owner's `/hold`, so only `/resume` here accepts it, not a 👍 on a notice."
			case noticed:
				h.How = "Only `/resume` here accepts it."
			}
			switch {
			case noticed:
				h.Link = link(notice)
			case recorded:
				h.Link = link(rec)
			case tr.Kind == discEdit || tr.Kind == discOwnEdit:
				h.Link = link(tr.ID)
			}
		}
		lines = append(lines, waitLine{Hold: h})
	}
	// An owner hold that stays: in.OwnerHeld, from what only a request can
	// tell, or one a marker records that no /resume ended (resolveLeft).
	// Not a hold for a PR, as a revision dropped the issue, which isn't an
	// owner hold, no /resume ends, and has an item of its own (waitDropped,
	// SPEC §6.4, §9.4).
	if in.OwnerHeld || resolveOwnerHeld(slices.DeleteFunc(resolveLeft(is.HeldStack.Holds, period, 0), droppedHold)) {
		lines = append(lines, waitLine{Text: "It's on an owner hold too, so it stays held after these until `/resume` ends that."})
	}
	return id, append(lines, waitLine{Text: "Post `/resume` here to accept every open trigger at once."})
}

// holdItemMarkerID names m, the transition marker that moved an issue into
// held, by the key that makes it unique (SPEC §5.2), or "" for none:
//   - event= as it is: a discussion hold's trigger key (SPEC §6.4, Keys
//     and records), such as c<comment id>, or a hand-set hold's label event ID;
//   - else cmd= after "cmd": a /hold's comment, or r<reaction id>, as
//     cmd502, which no trigger key looks like;
//   - else run= after "run".
func holdItemMarkerID(m github.Marker) string {
	switch {
	case m.Fields["event"] != "":
		return m.Fields["event"]
	case m.Fields["cmd"] != "":
		return "cmd" + m.Fields["cmd"]
	case m.Fields["run"] != "":
		return "run" + m.Fields["run"]
	}
	return ""
}

// news returns the keys that announce it (digestRenderNew): its Key, or,
// for a hold, hold-<n>-<trigger key> for each open trigger that no App
// comment mentioning notify names (holdItemTrigger.Mentioned), which may
// be none (SPEC §9.4). Each such trigger is a discussion hold of its own
// that nothing else mentioned, as a hold on a held issue writes no marker
// (SPEC §6.4, discHeldStack), so each is announced once, whatever order
// they're found in, and one resolved doesn't make the rest new again. A
// hold whose triggers are all mentioned is never new. Nor is an item read
// back from the digest's body (waitItem.Kept), which listed it already.
func (it waitItem) news() []string {
	if it.Kept != nil {
		return nil
	}
	if it.Kind != waitHold {
		return []string{it.Key}
	}
	var keys []string
	for _, l := range it.Lines {
		if l.Hold != nil && !l.Hold.Mentioned {
			keys = append(keys, fmt.Sprintf("%s-%d-%s", waitKeyPrefix[waitHold], it.Issue, l.Hold.Trigger.Key))
		}
	}
	return keys
}

// The lines of a question in the SPEC §9.1 format, as renderQuestions and
// triageFlagText write them. The question's text, inline'd, is all of its
// line up to the last "** Blocks: " that only a list of issues follows.
var (
	waitQuestionRE = regexp.MustCompile(`^\*\*([1-9][0-9]*)\. (.*)\*\* Blocks: #[0-9]+(?:, #[0-9]+)*$`)
	waitOptionRE   = regexp.MustCompile(`^   ([a-d])\. (.*)$`)
)

// waitQuestions returns the n questions under heading in body, the App's
// round or flag comment, each with its options in order, copied
// (waitLine.Copied). They follow heading, with blank lines between them,
// up to the first line that's neither: each numbered in turn, with 2 to 4
// options lettered in turn, of which the first, and only the first, must
// be the recommended one. Anything else, such as a format that has
// changed, gives one line of this file's own instead: missing.
func waitQuestions(body, heading string, n int, missing string) []waitLine {
	fallback := []waitLine{{Text: missing}}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	at := slices.Index(lines, heading)
	if at < 0 {
		return fallback
	}
	var out []waitLine
	questions, options := 0, 0 // options is the current question's
	for _, l := range lines[at+1:] {
		if q := waitQuestionRE.FindStringSubmatch(l); q != nil {
			if questions > 0 && options < 2 || q[1] != strconv.Itoa(questions+1) {
				return fallback
			}
			questions, options = questions+1, 0
			out = append(out, waitLine{Text: q[2], Copied: true, Question: questions})
			continue
		}
		if o := waitOptionRE.FindStringSubmatch(l); o != nil {
			rec := options == 0
			if questions == 0 || o[1] != string(rune('a'+options)) || rec && !strings.Contains(o[2], " (recommended): ") {
				return fallback
			}
			options++
			out = append(out, waitLine{Text: o[2], Copied: true, Option: o[1], Recommended: rec})
			continue
		}
		if l != "" {
			break
		}
	}
	if questions != n || options < 2 {
		return fallback
	}
	return out
}

// waitRank sets each item's Unblocks, 1 plus the open issues below its
// issue and the open issues it blocks, and sorts items in place by SPEC
// §9.4's order: the most unblocked first, then by kind (waitKind), then by
// priority, p0 first, then the oldest issue, and last by issue number, the
// comment linked and the key, so the order is total and the same input
// always gives the same order.
// Descendants are counted from the parents in snaps, every issue the
// daemon holds, by number. The poll drops a closed issue's snapshot, so
// the snapshots hold only open issues, and the walk never reaches a closed
// issue or what's below it: an open issue below a closed one doesn't count
// toward the closed one's ancestors (SPEC §9.4, "The order"). A snapshot
// read as its issue closed is closed till the next poll drops it: it's
// walked through, but not counted.
//
// The issues it blocks are its snapshot's Blocking, GitHub's count of the
// open issues its blocked-by links block, in any repo, which the issue's
// read, and the 10-minute listing of every open issue, give with no
// request of their own (transferUnlistedCheck). An issue with no
// snapshot, such as a closed one's closer state error, blocks none, but
// for a kept item's, which takes its count from the last listing of its
// issue (waitKept.Blocking). GitHub's count names no issue, so one both
// below the issue and blocked by it counts twice.
//
// Each issue has one parent, so the walk down from an issue meets each
// issue below it once, unless the parents loop back to the issue itself,
// which GitHub shouldn't allow: the walk stops there.
//
// A plan's approvals with the same Plan form a group (#270, SPEC §9.4,
// Plan order): the stories one plan filed are listed together, in the
// plan's item order (Index), whatever their priorities. The group sits
// where its best member would rank on its own by the rules above, and
// within it, members go by Index, then by those rules, so the order stays
// total. Every item outside a group ranks as it did, and an approval with
// no Plan, such as an epic's, ranks on its own.
func waitRank(items []waitItem, snaps map[int]*github.Snapshot) {
	children := map[int][]int{}
	for n, s := range snaps {
		if p := s.Parent; p != 0 {
			children[p] = append(children[p], n)
		}
	}
	count := func(n int) int {
		todo, open := []int{n}, 0
		for len(todo) > 0 {
			m := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			for _, c := range children[m] {
				if c == n {
					continue
				}
				todo = append(todo, c)
				if !snaps[c].Closed {
					open++
				}
			}
		}
		return open
	}
	for i := range items {
		items[i].Unblocks = 1 + count(items[i].Issue)
		if s := snaps[items[i].Issue]; s != nil {
			items[i].Unblocks += s.Blocking
		} else if k := items[i].Kept; k != nil {
			items[i].Unblocks += k.Blocking
		}
	}
	// SPEC §9.4's order of two items on their own.
	q3a := func(a, b waitItem) int {
		return cmp.Or(cmp.Compare(b.Unblocks, a.Unblocks), cmp.Compare(a.Kind.rank(), b.Kind.rank()), cmp.Compare(a.Priority, b.Priority),
			a.Created.Compare(b.Created), cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Comment, b.Comment), cmp.Compare(a.Key, b.Key))
	}
	best := map[int]waitItem{} // each group's best member, by Plan
	for _, it := range items {
		if b, ok := best[it.Plan]; it.Plan != 0 && (!ok || q3a(it, b) < 0) {
			best[it.Plan] = it
		}
	}
	// place is where it ranks: as its group's best member, or as itself.
	place := func(it waitItem) waitItem {
		if it.Plan != 0 {
			return best[it.Plan]
		}
		return it
	}
	slices.SortFunc(items, func(a, b waitItem) int {
		return cmp.Or(q3a(place(a), place(b)), cmp.Compare(a.Plan, b.Plan), cmp.Compare(a.Index, b.Index), q3a(a, b))
	})
}
