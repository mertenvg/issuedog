package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/trust"
)

// Daemon runs the loop (SPEC §8.1) on one repo. It keeps only an in-memory
// cache, rebuilt from GitHub on startup (SPEC §5): a snapshot of each open
// issue, the since= cursors, and, in its client, the ETag cache. Its first
// Iterate reads them all from GitHub.
type Daemon struct {
	// Step runs step 1. Iterate replaces its Trust with one loaded from main.
	// Its Commands and Reactions are the command and reaction handlers.
	Step *Step
	// Clone is the bare clone that config and trust are read from.
	Clone *repo.Repo
	// Config is the last config that loaded from main, with the
	// installation overrides applied over it (overrides).
	Config *config.Config
	// Work, if set, gets each issue whose step 1 succeeded on the snapshot
	// held, by number, with the Inputs it returned: stage work (Runs.Work).
	// A saved result on an issue step 1 didn't finish on this pass waits
	// (step1Gaps).
	Work func(ctx context.Context, ready []Ready) error
	// Digest, if set, keeps the digest issue: Iterate creates it, pins it,
	// handles its close, lists what waits on the owner in it and announces
	// new items (digest.go). Set or not, every digest is kept out of the
	// pipeline.
	Digest bool
	// Assign, if set, keeps each pipeline issue's assignees: the notify
	// users while something on it waits on the owner, and nobody otherwise
	// (assign.go). Set or not, what waits is listed for every issue.
	Assign bool
	// StoryMain, if set, merges main into the open story branches in step
	// 2, and files a conflict bug for a merge that conflicts
	// (story_main.go). Unset, a story branch's baseline stays where its
	// pushes leave it, as while such a merge waits.
	StoryMain bool

	// transferUnlistedAt is when every open issue was last listed, or the
	// listing last failed, for the held ones no longer there, by GitHub's
	// clock (transferunlisted.go).
	transferUnlistedAt time.Time
	// transferUnlistedPolled are the issues this pass's poll listed open,
	// never a pull request, as it lists each one that changed and the one
	// at its cursor, for that check (transferunlisted.go).
	transferUnlistedPolled map[int]bool
	// transferUnlistedDropped are the issues dropped as gone since the
	// last listing that worked, by two reads or, for one the digest's
	// title rule held, two answers (digestHistoryGone), so a pass that
	// holds no issue lists still, and brings back a live one wrongly
	// dropped (transferunlisted.go).
	transferUnlistedDropped map[int]bool

	digest        digestState
	digestCache   map[int][]waitItem // what waits on the owner, by issue, after its last good step 1, for the digest and assignment
	assignManaged map[int]bool       // issues whose assignees assignment keeps, as of their last pass (assign.go)
	assignDropped map[string]bool    // logins, in lower case, GitHub wouldn't assign (assignDrop)
	assignFor     string             // the notify list, in lower case, that assignDropped was found with
	assignLater   map[int][]string   // this pass's unassigns put off until after its stage work, by issue (assignLaterPass)
	snaps         map[int]*github.Snapshot
	inputs        map[int][]github.Comment // only for snapshots step 1 succeeded on
	openErrs      map[int]bool             // issues with an open state error after their last step 1
	stale         map[int]bool             // issues to read again
	missing       map[int]bool             // stale issues found gone since their last good read
	// step1Gaps are the issues step 1 didn't finish on this pass: their
	// read or step 1 failed, or failed or waits for its next pass on an
	// issue whose visit may write to them (step1GapsTouched), a /hold or
	// /resume on one waits for one on an ancestor
	// (holdOrderWaits), or their read found them gone, once, which may be
	// wrong. Step 1 may have left a command on one unhandled, such as a
	// /hold whose first write failed, which would drop a saved result, so a
	// saved result on one isn't applied this pass (Runs.resume, SPEC §8.2).
	step1Gaps     map[int]step1Gap
	issuesSince   time.Time
	commentsSince time.Time
	polled        time.Time // when the last poll began
	relabel       bool      // a reload added models whose labels aren't created yet

	// configData is main's config file as it last loaded well, which
	// SetOverrides parses again with a new set.
	configData []byte
	// overrides are the installation overrides applied over main's config
	// on each reload, in key order (SPEC §13).
	overrides []config.Override
	// settingsRestored is set once a start has restored the overrides from
	// the newest settings record, or found none (settings_state.go).
	settingsRestored bool
	// settingsCandidates are the closed issues with the settings label
	// that the start's first poll listed, by number, with their closed_at,
	// till the overrides are restored from them (settingsRestore).
	settingsCandidates map[int]time.Time
	// settingsRecords are the App's comments that the polls listed with a
	// settings record, by ID, with their issue, till the overrides are
	// restored: only a candidate with one is read (settingsRestore).
	settingsRecords map[int64]int
	// settingsFound is the set a start read from a record while
	// SetOverrides refuses it, tried again after each reload till it takes.
	settingsFound *settingsFound

	// startPolled is set once the start's first poll has listed the
	// issues. The poll after digestDrop lists every issue again too, but
	// isn't the start's: only the start's applies its rules (closingList,
	// digestRestartList).
	startPolled bool

	// stepRead are the snapshots step 1 ran on in this pass, by issue,
	// whether it succeeded or not, or the issue was touched after: for
	// the apply of a lease Work resumes (Runs.resume), as step 1 may have
	// 👍'd an answer on one that the apply's own read doesn't list yet.
	// On one whose step 1 didn't finish, the lease waits instead
	// (step1Gaps), so only a touched issue's is read here. Nil outside
	// Iterate's step 1 and Work.
	stepRead map[int]*github.Snapshot

	// digestRestartUnknown are the issues the digest may list items for
	// that digestCache doesn't hold: each the start's first poll listed
	// open, and each a poll listed closed with items cached, till step 1
	// succeeds on it (digestrestart.go).
	digestRestartUnknown map[int]bool
	// digestKept are the items the start read back from the digest's
	// body, by issue, for the issues in digestRestartUnknown, till each
	// leaves it (digestkept.go).
	digestKept map[int][]waitItem
	// digestKeptListed is what the last listing that had it showed of each
	// issue in digestRestartUnknown, for its kept items' rank while no
	// snapshot of it is held (digestKeptList).
	digestKeptListed map[int]digestKeptListing

	// epicCloseDue are the epics planned into stories, by number, with the
	// children each waits on to close, after its last good step 1
	// (epicclose.go).
	epicCloseDue map[int][]int
	// epicCloseHeld are the epics whose children have all closed that
	// open issues hold open, by number, with those issues, each with the
	// updated_at of the snapshot held of it then, or the zero time for
	// none: each one's link below the epic someone untrusted removed
	// (epicCloseUnlinked).
	epicCloseHeld map[int]map[int]time.Time
	// epicUnlinks are the issues whose snapshot named a parent that the
	// next one read doesn't, by number, with that parent: one whose
	// removal's event is late holds an epic open (epicUnlinkNote).
	epicUnlinks map[int]epicUnlink

	closingSeen  map[int]closingListed   // closed issues whose close is judged, as they were listed then (closing.go)
	closingDue   map[int]*gogithub.Issue // closed issues with a close to judge, as last listed (closingList)
	closingGone  map[int]bool            // closed issues whose close's judging found them gone, with no good judging since (closingPass)
	closingBelow map[int]int             // closed issues with a close to judge, or reopened by its judging, with the parent their last snapshot named, or else the poll listed (closingBelowSet)
	// closedListed are the issues the poll last listed closed, never a
	// pull request, for a finished story's children (digestDoneStands).
	closedListed map[int]bool
	// closerErrOn are the closed issues whose close stays unjudged while a
	// closer state error stands on them, for the digest (closererr.go).
	closerErrOn map[int]closerErrClosedOn
	// pickStale is set once a poll lists an issue changed since the pick's
	// last search for the blocked ready tasks, so its next one asks again
	// (Runs.pickSearch).
	pickStale bool

	// prs are the PRs the App opened, by number, as the poll last listed
	// each, or a write to it answered (prs.go).
	prs map[int]listedPR
	// prOf is each task's PR (taskPR), by task, after its last good step
	// 1, for the PR's priority label (prLabelPass).
	prOf map[int]int
	// prManaged are the PRs assignment assigned while their pull request
	// item stood, so it unassigns notify from each once the item ends
	// (assignPRs).
	prManaged map[int]bool
	// prRead are the open PRs the App opened whose timeline step 2 reads
	// when it next judges them: each the poll listed as changed, its
	// updated_at moved, and each whose last read judged nothing or failed
	// (pr_reconcile.go).
	prRead map[int]bool
	// prJudged is the comment holding each task's latest transition when
	// step 2 last judged its PR at pr-open, by task, so a task back at
	// pr-open by another move, as from a hold, is judged again
	// (prJudgeOpen).
	prJudged map[int]int64
	// prTrusted is whether the user who made each reopened event on a
	// task's PR is trusted, by event, asked once while the daemon runs
	// (prReopenTrusted).
	prTrusted map[int64]bool
	// prDirt is the dirty content of each task at pr-open or needs-human,
	// or in a story at in-progress or verifying with a PR, for its merge,
	// by task, after its last good step 1, which step 2 moves it with
	// (prDirtSet).
	prDirt map[int]Dirt
	// droppedDirt is the dirty content of each issue held for a PR, as a
	// revision dropped it, by issue, after its last good step 1, which step
	// 2 closes it with once its hold ends (dropped_pass.go).
	droppedDirt map[int]Dirt
	// prPolls counts the polls that listed a pull request changed, so the
	// PR step that waits on someone else's open PR tries again only once
	// one has (Runs.prExists).
	prPolls int
	// prStalls is the PR step's wait on each task at verifying that the
	// digest lists as a stalled task, by task: someone else's open PR from
	// its branch, or someone else's tip on it, or after a restart the
	// item read back for it, till the PR step judges it (pr_open.go).
	prStalls map[int]prStall
	// prWaiting is the move out of pr-open step 2, or step 4 for its
	// target's moving, main's or its story branch's tip's (Runs.mainMoved),
	// found for each task, by task, that waits for the worker: one into
	// verifying or in-progress, made once the worker is free, and dropped
	// when the task moves or its PR changes (prWaitingFor), or for a new
	// head, when the branch moves on from it (prWaitingTip), or for its
	// target's moving, when the target moves again (prWaitingMain).
	prWaiting map[int]Move
	// prHeadWarned is the key of the last warning step 2 logged for each
	// task's branch, by task, so a wait that lasts is warned of once
	// (prHeadWarnOnce).
	prHeadWarned map[int]string
	// prMergeLogged is the key of the last log of why each task's PR into
	// its story branch isn't merged, by task, so a wait that lasts, or a
	// refusal of one head, is logged once (prMergeOnce). A closed task's
	// is pruned (Runs.pruneClosed).
	prMergeLogged map[int]string
	// prMergeFailed is, for each task at pr-open whose verified head a
	// person pushed, by task, the head the App's newest issuedog/verify was
	// read as failure on, so it's read once a head (prPersonFailed).
	prMergeFailed map[int]string
	// prMergeRefused is GitHub's last refusal of each task's PR's merge
	// into its story branch, by task, so the merge waits, with no request,
	// till its head, its PR or its story branch's tip changes (prMerge).
	prMergeRefused map[int]prRefusal
	// mergeJudged holds the pass of the checks on the merge with its
	// target of each task at pr-open, main's commit or its story branch's
	// tip, by task, keyed by its head and the target's commit, so they
	// don't run again until either changes (Runs.mainMoved), and step 2
	// merges a task's PR onto a story branch's tip that moved since its
	// verify only once its merge with that tip passed (prMergeOnto).
	mergeJudged map[int]checksPassed
	// workerLeased is whether a run's lease held the worker when Work last
	// ended (Runs.Work), for step 2's moves that take it (workerFree).
	workerLeased bool

	// tips is each story branch's tip as step 4 last judged it, or read its
	// App issuedog/tip naming the branch after a restart, by branch, so an
	// unchanged tip is checked once and costs no request (Runs.tipCheck,
	// tipSuccess). A closed story's branch is pruned (Runs.pruneClosed).
	tips map[string]tipJudged
	// tipsMerged is, by story branch, the tip the App last merged a task's
	// PR onto, which is the branch's tip no more, though the bare clone
	// names it till the next sync, which forgets it (reload,
	// tipMergedOnto). A closed story's branch is pruned (Runs.pruneClosed).
	tipsMerged map[string]string
	// tipFailed is, by story branch, the tip whose checks last failed to
	// run or post, and when, so step 4 backs it off for tipBackoff
	// (tipBackedOff), in memory alone. A closed story's branch is pruned
	// (Runs.pruneClosed).
	tipFailed map[string]tipFailure
	// storyWarned is the key of the last warning logged for each story, or
	// task in one, by issue number, so a wait that lasts is warned of once
	// (storyWarnOnce). A closed issue's is pruned (Runs.pruneClosed).
	storyWarned map[int]string
	// storyMainLogged is the key of the last log of why main isn't merged
	// into each story's branch, by story, so a wait that lasts, as on a
	// stale lease, is logged once (storyMainOnce).
	storyMainLogged map[int]string
	// storyMainFiled is, by story, the story branch's tip and main's commit,
	// as "<tip>@<main>", whose merge conflicted and was filed, or refused,
	// so the pair isn't merged and filed again while the daemon runs
	// (story_main.go).
	storyMainFiled map[int]string

	// branchSets is what the daemon remembers, while it runs, of each held
	// issue's set of branches with its prefix, by issue: the set it saw
	// last, and when it saw it change, for its branches error's key
	// (branches.go).
	branchSets map[int]branchesSeen
	// branchErrs is the branches state error that stands on each held
	// issue, or none, as step 2 or the pick last judged it, by issue, so
	// step 1 ends one whose key changed (branchesNow), and runs and the
	// pick wait while one stands (branches.go).
	branchErrs map[int]branchesStand
}

// CurrentTrust is a github.Trust that asks st.Trust on each call. Iterate's
// reloads replace st.Trust, so a trigger built once, such as
// ApproveByReaction's, takes this to keep up with CODEOWNERS on main.
// During one of Iterate's visits it asks the visit's trust
// (Step.trustOnceTrust), over st.Trust as it is then, so a held issue's
// reaction triggers, such as ResolveByReaction's, which look for its
// triggers again, ask nobody step 1 asked already (#192's verify note).
func (st *Step) CurrentTrust() github.Trust { return currentTrust{st} }

type currentTrust struct{ st *Step }

func (c currentTrust) Trusted(ctx context.Context, login string) (bool, error) {
	ok, err := c.st.trustOnceTrust().Trusted(ctx, login)
	if err != nil {
		return false, fmt.Errorf("current trust: %w", err)
	}
	return ok, nil
}

// DiscAccess asks st.Trust's DiscAccess (github.DiscTrust), so a trigger
// built once judges write collaborators by CODEOWNERS on main too. A Trust
// without it knows no write collaborator who isn't trusted.
func (c currentTrust) DiscAccess(ctx context.Context, login string) (trusted, writer bool, err error) {
	dt, ok := c.st.trustOnceTrust().(github.DiscTrust)
	if !ok {
		if trusted, err = c.Trusted(ctx, login); err != nil {
			return false, false, fmt.Errorf("current access: %w", err)
		}
		return trusted, false, nil
	}
	if trusted, writer, err = dt.DiscAccess(ctx, login); err != nil {
		return false, false, fmt.Errorf("current access: %w", err)
	}
	return trusted, writer, nil
}

// CurrentModels returns d.Config's models.allowed as of the call, or none
// before a config loads. Iterate's reloads replace d.Config, so a handler
// built once, such as SettingCommands', takes this method to keep up with
// the config on main.
func (d *Daemon) CurrentModels() config.Models {
	if d.Config == nil {
		return config.Models{}
	}
	return d.Config.Models
}

// Ready is an issue whose step 1 succeeded on S, with its Inputs.
type Ready struct {
	S      *github.Snapshot
	Inputs []github.Comment
}

// Run iterates until ctx is done, sleeping loop.idle_sleep after each
// iteration, and logs each iteration's errors. After each iteration it
// logs, on one line, what the pass cost against the rate limit: its
// requests, its 304s, and each resource's remaining of its limit (SPEC
// §8.1, Polling cost). The first pass's line counts the requests made
// before it, at startup, too.
func (d *Daemon) Run(ctx context.Context) {
	for {
		if err := d.Iterate(ctx); err != nil && ctx.Err() == nil {
			logr.Errorf("loop iteration on %s/%s: %v", d.Step.Owner, d.Step.Repo, err)
		}
		logr.Infof("pass on %s/%s cost %s", d.Step.Owner, d.Step.Repo, d.Step.Client.Meter.Take())
		t := time.NewTimer(d.Config.Loop.IdleSleep)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// Iterate runs one iteration, all but the sleep. It syncs the clone and
// reloads config and trust, polls for changes, judges the closes still to
// judge (closingPass), reads changed issues again, those it reopened
// included, then runs step 1 on them and on every issue at spec-review or
// plan-review, whose 👍s change no updated_at (SPEC §8.1), on every issue with
// triage:ask, a flag waiting on a 👍 (FlagByReaction), and on every issue
// that had an open state error after its last step 1, waiting on a 👍 too
// (ErrorByReaction), on every held issue, for its discussion
// triggers (discHeldLabel), and on every issue at needs-human, for a human
// task's blockers, whose close changes no updated_at of its own
// (humanBlocked, #287), and for the 👍s on a human task itself, which
// change none either (DoneByReaction, #286), and on every issue at
// clarifying or planning whose latest transition is an interviewer or
// planner round (roundWaits), for the 👍s on it, which change none either
// (AnswerByReaction). Each visit ends with
// ChildrenVisit, which creates the children of a plan approved on the
// issue (children.go); the children it writes to are touched. Then
// FollowUpsVisit files the follow-ups of a task's passes
// (followup_file.go); the task is touched once it writes to it. On each
// issue step 1 succeeds on, it caches what waits on the owner
// (digestCacheSet), with the issue's dirty content, which
// openErrAny takes too; an issue whose read or step 1 fails keeps its last
// items, and one that closes or leaves the listing loses them. Then step 2
// judges each task's PR at pr-open, or on the hand-off for its close
// (prPass), and moves the task, with its items found again, and closes
// each issue a revision held for a PR whose hold has ended (droppedPass),
// with its items found again too. Then it
// closes each epic planned into stories whose children have all closed
// (epicClosePass, #251), says on each finished story that it is
// (storyDonePass), judges each open issue's branches state error
// (branchesPass), merges main into an open story branch whose tip passed
// its checks (storyMainPass), keeps each task's PR's priority label
// (prLabelPass), the digest (digestPass), the cc line of each PR that
// waits on the owner (prCCPass), and then the assignees
// (assignPass), whose failures stop nothing. Then it hands Work the issues ready for it, and
// last makes the unassigns assignPass put off until after it
// (assignLaterPass). It returns the errors of the issues it couldn't read
// or run step 1 on, which the next Iterate reads again, and on which Work
// applies no saved result this pass (step1Gaps), as on one such an
// issue's visit may write to, one whose /hold or /resume waits for an
// ancestor's, or one whose read found it gone the first time. An issue
// whose labels CheckLabels holds back (ErrLabelsHeld), or that it closed
// again (errClosingClosedAgain), is no error: like a touched issue, it
// gets nothing more this pass, and is read again on the next. Nor does
// Work apply a saved result this pass on one its visit may write to.
func (d *Daemon) Iterate(ctx context.Context) error {
	if d.snaps == nil {
		d.snaps, d.inputs, d.stale = map[int]*github.Snapshot{}, map[int][]github.Comment{}, map[int]bool{}
		d.missing = map[int]bool{}
	}
	if d.openErrs == nil { // reread may have made the others
		d.openErrs = map[int]bool{}
	}
	d.step1Gaps = map[int]step1Gap{}
	// Step 1 ends a branches state error by what step 2 or the pick last
	// judged of the issue's branches (openErrors).
	d.Step.branchesNow = d.branchesNow
	d.reload(ctx)
	d.closerErrBegin() // a pass, for the closer questions' counts (closererr.go)
	if d.Step.Trust == nil {
		return errors.New("no trust has loaded from main yet")
	}
	// A revert of an issue type reads the org's types' names once in the
	// steps below, and only if it needs them; Work's applies read their own.
	d.Step.typeRenamePass(true)
	defer d.Step.typeRenamePass(false)
	d.polled = time.Now()
	if err := d.poll(ctx); err != nil {
		return fmt.Errorf("poll %s/%s: %w", d.Step.Owner, d.Step.Repo, err)
	}
	// A start's overrides come from the newest settings record, before
	// step 1, so this pass's runs already use them (settings_state.go).
	d.settingsRestore(ctx)
	// Closes still to judge, before the reads: an issue it reopens is read
	// and visited this pass (closing.go).
	var errs []error
	if err := d.closingPass(ctx); err != nil {
		errs = append(errs, err)
	}
	// A label left out, which a rename changes no updated_at for, is
	// removed once it falls due: read its issue again then, and no sooner.
	now := d.Step.Client.Now()
	for n := range d.snaps {
		if d.Step.unexplainedDue(n, now) {
			d.stale[n] = true
		}
	}
	// A login with no permission record is asked about again once its
	// wait is up (discNoRecord): read the issues it was asked for again,
	// so an act it made meanwhile is judged.
	for _, n := range d.Step.discNoRecordDue(now) {
		if _, ok := d.snaps[n]; ok {
			d.stale[n] = true
		}
	}
	// A held issue the open issues, listed once in a while, leave out, as
	// a transfer does, is read again, once, and one they list that isn't
	// held, as when wrong answers dropped it, is read. It comes after the
	// issues marked to be read again above, as one this pass reads anyway
	// keeps the two reads that drop it (transferunlisted.go).
	if err := d.transferUnlistedCheck(ctx); err != nil {
		errs = append(errs, err)
	}
	read := map[int]bool{}
	for _, n := range slices.Sorted(maps.Keys(d.stale)) {
		if d.digest.has(n) { // never in the pipeline, as when a command touched it
			delete(d.stale, n)
			continue
		}
		prev := d.snaps[n] // for a link it no longer shows (epicUnlinkNote)
		delete(d.snaps, n)
		delete(d.inputs, n)
		if _, held := d.digest.titled[n]; held { // maybe the digest: read once judged (digestHistoryHold)
			continue
		}
		s, err := d.Step.Client.Snapshot(ctx, d.Step.Owner, d.Step.Repo, n)
		switch {
		case gone(err) && d.missing[n]:
			// A failed read between the two shows nothing, so it doesn't count.
			logr.Infof("%s/%s#%d is gone, deleted or transferred, on two reads with no good one between, so it's dropped: %v", d.Step.Owner, d.Step.Repo, n, err)
			delete(d.stale, n)
			delete(d.missing, n)
			delete(d.openErrs, n)
			delete(d.digestCache, n)
			d.digestRestartGone(n)
			delete(d.assignManaged, n)
			d.Step.forgetLabels(n)
			d.transferUnlistedDrop(n)
		case gone(err):
			// One answer may be wrong, so it's read again next pass.
			logr.Infof("%s/%s#%d looks gone, deleted or transferred, so it's read again: %v", d.Step.Owner, d.Step.Repo, n, err)
			d.missing[n] = true
			// If it's there after all, step 1 hasn't run on it: the next
			// read either drops it or runs step 1, so its wait isn't counted.
			d.step1Gaps[n] = step1Gap{why: "its read found it gone, which may be wrong", uncounted: true}
		case err != nil:
			errs = append(errs, err)
			d.step1Gaps[n] = step1Gap{why: "its read failed"}
		default:
			d.epicUnlinkNote(prev, s)
			d.snaps[n], read[n] = s, true
			delete(d.stale, n)
			delete(d.missing, n)
		}
	}
	d.stepRead = map[int]*github.Snapshot{} // for a lease Work resumes
	defer func() { d.stepRead = nil }()
	// A command may write to other issues, such as a /hold's descendants,
	// whose snapshots are then out of date: those skip step 1 and Work, and
	// are read again next pass. But one whose items the digest may list
	// while none is cached, as on a restart's first pass, is read again at
	// its turn, and visited for them, so the digest doesn't drop them, but
	// still skips Work, unless a visit that failed may write to it
	// (digestRestartRead). Its assignees are judged on the items its visit
	// found, as the digest lists them, all the same (again, assignPass).
	touched, touches, again := map[int]bool{}, digestRestartTouches{}, map[int]bool{}
	d.Step.Touched = func(n int) { touched[n] = true; touches.touch(n) }
	defer func() { d.Step.Touched = nil }()
	// An ancestor a /hold or /resume waits for is read again next pass, so
	// it's visited then, though nothing on it changed (#243).
	d.Step.holdOrderReread = func(n int) { d.stale[n] = true }
	defer func() { d.Step.holdOrderReread = nil }()
	// The issue whose /hold or /resume waits gets no saved result applied
	// this pass, as that command is unhandled (SPEC §8.2).
	d.Step.holdOrderWaited = func(n int) {
		d.step1Gaps[n] = step1Gap{why: "a /hold or /resume on it waits for one on an ancestor"}
	}
	defer func() { d.Step.holdOrderWaited = nil }()
	// A command on the digest is never handled, as no pass visits it, so
	// none waits for it (#415), and the walk up from an issue under it
	// passes over it with no snapshot (#498).
	d.Step.madeAboveDigest = d.digest.has
	defer func() { d.Step.madeAboveDigest = nil }()
	// A follow-up's 👍 trigger finds its addendum in its story's snapshot,
	// as held, at no request (FollowUpByReaction).
	d.Step.heldSnap = func(n int) *github.Snapshot { return d.snaps[n] }
	defer func() { d.Step.heldSnap = nil }()
	// A revision's drop holds a task whose PR the poll lists open or
	// merged, in place of its close (droppedOne), at no request.
	d.Step.PROpenOf = d.droppedPROpen
	defer func() { d.Step.PROpenOf = nil }()
	for _, n := range slices.Sorted(maps.Keys(d.snaps)) {
		reread := touched[n] && d.digestRestartRead(ctx, n, &touches) // as on a restart's first pass
		s := d.snaps[n]
		if !reread && (touched[n] || (!read[n] && !slices.ContainsFunc(s.Labels, isReview) && !slices.ContainsFunc(s.Labels, flagAsked) &&
			!slices.ContainsFunc(s.Labels, discHeldLabel) && !slices.ContainsFunc(s.Labels, isNeedsHuman) &&
			!roundWaits(s, d.Step.AppSlug) && !followUpWaits(s, d.Step.AppSlug) &&
			!d.openErrs[n])) {
			continue
		}
		touches.begin()
		d.stepRead[n] = s
		// ReviewVisit, on an issue read again too, posts a revision for a body
		// edit; it does nothing at any other stage than spec-review. The
		// visit's Dirty calls ask trust about each editor once (#174).
		d.Step.trustOnceBegin()
		in, err := d.Step.Run(ctx, s)
		if err == nil {
			err = d.Step.ReviewVisit(ctx, s)
		}
		if err == nil {
			err = d.Step.IntakeVisit(ctx, s)
		}
		if err == nil {
			err = d.Step.FlagVisit(ctx, s)
		}
		// AnswerVisit sends a task whose implementer or verifier round has
		// an answer back to ready (taskanswer.go).
		if err == nil {
			err = d.Step.AnswerVisit(ctx, s)
		}
		// ChildrenVisit, last, creates the children of a plan the visits
		// above may just have approved, so they land in the same pass. The
		// children it writes to are Touched.
		if err == nil {
			err = d.Step.ChildrenVisit(ctx, s)
		}
		// FollowUpsVisit files the follow-ups of a task's passes, after its
		// commands and reactions too. The task is Touched once it writes to
		// it.
		if err == nil {
			err = d.Step.FollowUpsVisit(ctx, s)
		}
		// DecisionsVisit writes the plan's and the runs' decisions into the
		// body's Decisions section, after every move above (decisions.go).
		if err == nil {
			err = d.Step.DecisionsVisit(ctx, s)
		}
		// The open errors and what waits on the owner are read from the
		// snapshot as the visits left it, with one look at its dirty content.
		var dirt Dirt
		var holds []discTrigger
		ownerHeld, blocked := false, false
		if err == nil {
			dirt, err = d.Step.Dirty(ctx, s, d.Step.trustOnceTrust())
		}
		if err == nil { // a closer state error step 1 found due (closererr.go)
			err = d.Step.closerErrPost(ctx, s, dirt)
		}
		if err == nil {
			d.openErrs[n], err = d.Step.openErrAny(s, in, dirt)
		}
		if err == nil { // a held issue's open triggers, for its hold item (#192)
			holds, ownerHeld, err = d.Step.holdItemFind(ctx, s, dirt)
		}
		if err == nil { // a human task's blockers, for its item (#287)
			blocked, err = d.humanBlocked(ctx, s, dirt)
		}
		d.Step.trustOnceEnd()
		if err != nil { // its commands may be half done (digestRestartRead)
			touches.fail()
		}
		if errors.Is(err, ErrLabelsHeld) || errors.Is(err, errClosingClosedAgain) {
			// Like a touched issue: nothing more this pass, and read again.
			logr.Infof("%s/%s#%d waits for its next pass: %v", d.Step.Owner, d.Step.Repo, n, err)
			touched[n] = true
			// Its command may be half done all the same, as when a /hold
			// on n stopped on a descendant whose labels are held back.
			d.step1GapsTouched(n, touches.visit, "waits for its next pass")
			continue
		}
		if err != nil {
			errs = append(errs, err)
			delete(d.inputs, n)
			d.stale[n] = true
			d.step1Gaps[n] = step1Gap{why: "step 1 failed on it"}
			// So did it on the issues the visit may write to, such as a
			// /hold's descendants, as its command may be half done.
			d.step1GapsTouched(n, touches.visit, "failed")
			continue
		}
		d.inputs[n] = in
		d.digestCacheSet(s, in, dirt, holds, ownerHeld, blocked) // for assignment too, so with the digest off as well
		d.digestRestartKnow(n)
		d.epicCloseSet(s, dirt)
		d.prDirtSet(s, dirt) // for step 2's moves (pr_reconcile.go)
		// For step 2's close of an issue held for a PR (dropped_pass.go).
		d.droppedSet(s, dirt)
		if reread {
			again[n] = true
		}
	}
	for n := range touched {
		delete(d.inputs, n)
		d.stale[n] = true
	}
	// Step 2: a task's PR closed, or reopened, at pr-open or on its
	// hand-off (pr_reconcile.go). A task it moves skips Work, but its
	// assignees are judged this pass, on the items its move left.
	prMoved, err := d.prPass(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	maps.Copy(again, prMoved)
	// An issue a revision held for a PR closes once the PR closes without
	// merging, or nothing below it is open (dropped_pass.go).
	droppedClosed, err := d.droppedPass(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	maps.Copy(again, droppedClosed)
	if err := d.epicClosePass(ctx); err != nil { // an epic whose stories have all closed (epicclose.go)
		errs = append(errs, err)
	}
	if err := d.storyDonePass(ctx); err != nil { // a story whose children have all closed (storydone.go)
		errs = append(errs, err)
	}
	// Two or more branches with an issue's prefix, or none for a story
	// whose work started, are a branches state error (branches.go).
	if err := d.branchesPass(ctx); err != nil {
		errs = append(errs, err)
	}
	// main merged into one open story branch whose tip passed its checks,
	// after the PR pass, so a task ready to merge goes first
	// (story_main.go).
	if d.StoryMain {
		if err := d.storyMainPass(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if err := d.prLabelPass(ctx); err != nil { // each task's PR carries its priority (prs.go)
		errs = append(errs, err)
	}
	if err := d.digestPass(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := d.prCCPass(ctx); err != nil { // a PR that waits on the owner mentions notify (prs.go)
		errs = append(errs, err)
	}
	if err := d.assignPass(ctx, again); err != nil {
		errs = append(errs, err)
	}
	d.Step.typeRenamePass(false)
	if d.Work != nil {
		var ready []Ready
		for _, n := range slices.Sorted(maps.Keys(d.inputs)) {
			ready = append(ready, Ready{S: d.snaps[n], Inputs: d.inputs[n]})
		}
		if err := d.Work(ctx, ready); err != nil {
			errs = append(errs, fmt.Errorf("stage work: %w", err))
		}
	}
	if err := d.assignLaterPass(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// step1GapsTouched records in step1Gaps the issues that n's visit, which
// failed or waits for its next pass (how), may write to (touched, from
// Step.Touched), such as each open descendant of a /hold on n, reached or
// not: its command may be half done, and its rest would drop a saved
// result on one (SPEC §8.2). An issue with a gap of its own keeps it, as
// n does when its own /hold or /resume waits (holdOrderWaits).
func (d *Daemon) step1GapsTouched(n int, touched map[int]bool, how string) {
	for t := range touched {
		if _, ok := d.step1Gaps[t]; !ok {
			d.step1Gaps[t] = step1Gap{why: fmt.Sprintf("the visit of #%d, which may write to it, %s", n, how)}
		}
	}
}

// step1Gap is why step 1 didn't finish on an issue this pass
// (Daemon.step1Gaps), and whether a saved result's wait for it is
// uncounted, not a failure to apply (Runs.resume).
type step1Gap struct {
	why       string
	uncounted bool
}

// reread makes the next Iterate read issue n again, and gives Work none of
// its snapshot until then. gone counts a read that found it gone, deleted
// or transferred, as one of the two that drop it.
func (d *Daemon) reread(n int, gone bool) {
	if d.stale == nil {
		d.snaps, d.inputs, d.stale, d.missing = map[int]*github.Snapshot{}, map[int][]github.Comment{}, map[int]bool{}, map[int]bool{}
	}
	delete(d.inputs, n)
	d.stale[n] = true
	if gone {
		d.missing[n] = true
	}
}

// reload syncs the clone, then loads config and trust from main, the config
// with the installation overrides applied over it, which a line logs. A
// failure keeps the last good ones, and is logged. The Applier's IssueTypes follows
// the config's types, and on a repo that uses labels, no issue type waits
// (typeWaitClear). A config that allows a new model
// gets its labels created, until that succeeds.
func (d *Daemon) reload(ctx context.Context) {
	a := d.Step.Applier
	token, err := a.Client.Token(ctx)
	if err == nil {
		err = d.Clone.Sync(ctx, token)
	}
	if err != nil {
		logr.Errorf("syncing the clone of %s/%s failed, so the last good config and trust stay: %v", a.Owner, a.Repo, err)
		return
	}
	// The sync brings each story branch's tip past the App's merges onto
	// it, so no tip the App merged onto is held back any more
	// (tipMergedOnto).
	d.tipsMerged = nil
	if data, cfg, err := config.LoadWith(ctx, d.Clone, d.overrides); err != nil {
		with := ""
		if len(d.overrides) > 0 {
			with = fmt.Sprintf(" with its %d installation settings overrides", len(d.overrides))
		}
		logr.Errorf("loading the config of %s/%s from main%s failed, so the last good one stays: %v", a.Owner, a.Repo, with, err)
	} else {
		d.configData = data
		d.useConfig(cfg)
		if len(d.overrides) > 0 {
			logr.Infof("%s/%s: applying %s", a.Owner, a.Repo, overridesLine(d.overrides))
		}
	}
	if d.Config != nil {
		d.configFollow()
	}
	// A switch to types: labels leaves no issue type waiting (#246).
	d.typeWaitClear()
	if d.relabel {
		d.relabel = !d.ensureLabels(ctx)
	}
	if tr, err := trust.Load(ctx, d.Clone, a.Client.Client, a.Owner, a.Repo); err != nil {
		logr.Errorf("loading the trust of %s/%s from main failed, so the last good one stays: %v", a.Owner, a.Repo, err)
	} else {
		d.Step.Trust = tr
	}
}

// poll lists the issues, then the comments, updated since the cursors, and
// marks as stale each open issue that changed. Each cursor moves to the
// newest updated_at GitHub returned. A list whose cursor moved is read once
// more from there, so the next poll of an unchanged repo repeats that
// request and gets a 304. Closed issues and pull requests are dropped from
// the pipeline, and so are digests, which it records, with the App's
// digest-new comments (digest.go). A pull request the App opened is kept,
// as listed (prKeep), for the digest, assignment, its priority label and
// step 2, which reads one listed as changed (prPass), and a poll that
// lists any pull request changed is counted (Daemon.prPolls). One only the
// digest's title rule would take is judged after
// the comments (digestTake). A closed issue whose close is still to judge
// is kept for closingPass (closingList), and an open one forgets its close.
// Which issues it last listed closed it keeps too (closedListed), adding
// each one listed closed and dropping each one listed open, for a finished
// story's children (#278): a start's first poll lists every issue, and
// each later one every issue that changed, so a close or reopen is never
// missed. The issues it lists open, it keeps for this pass alone
// (transferUnlistedPolled). One it lists updated after its cursor, open or
// closed, but for a pull request, marks the pick's search stale
// (pickStale).
func (d *Daemon) poll(ctx context.Context) error {
	a := d.Step.Applier
	start := !d.startPolled // a start's first poll, which lists every issue
	d.transferUnlistedPolled = map[int]bool{}
	prListed := false // a pull request listed past the cursor (Daemon.prPolls)
	for range 2 {
		since := d.issuesSince
		issues, err := a.Client.IssuesSince(ctx, a.Owner, a.Repo, since)
		if err != nil {
			return fmt.Errorf("poll issues: %w", err)
		}
		d.startPolled = true
		for _, is := range issues {
			d.issuesSince = latest(d.issuesSince, is.GetUpdatedAt().Time)
			n := is.GetNumber()
			if !is.IsPullRequest() && is.GetUpdatedAt().After(since) {
				// Open or closed, past the cursor, so not the repeat of the
				// one at it: a change the pick's search may not have seen.
				d.pickStale = true
			}
			if is.IsPullRequest() && is.GetUpdatedAt().After(since) {
				prListed = true
			}
			switch {
			case is.IsPullRequest():
			case is.GetState() == "open":
				delete(d.closedListed, n)
				d.transferUnlistedPolled[n] = true
			default:
				if d.closedListed == nil {
					d.closedListed = map[int]bool{}
				}
				d.closedListed[n] = true
			}
			switch {
			case is.IsPullRequest():
				d.prKeep(is) // one the App opened (prs.go)
			case d.digest.listed(a.AppSlug, is) || is.GetState() != "open": // a digest is never in the pipeline
				if start && is.GetState() != "open" {
					d.settingsList(is) // for settingsRestore
				}
				if is.GetState() != "open" && !d.digest.has(n) {
					// A close still to judge is kept (closing.go), with
					// the parent it was held open below, or else the
					// one listed.
					d.closingList(is, start, d.snaps[n] != nil && slices.ContainsFunc(d.snaps[n].Labels, isStageLabel))
					d.closingBelowSet(n, d.snaps[n], parentOf(is.GetParentIssueURL()))
				}
				d.leave(n)
			case changed(d.snaps[n], is):
				d.closingForget(n)
				d.stale[n] = true
				d.digestRestartList(n, start)
				d.digestKeptList(is) // for a kept item's rank if its read fails (digestkept.go)
			}
		}
		if d.issuesSince.Equal(since) {
			break
		}
	}
	if prListed {
		d.prPolls++
	}
	for range 2 {
		since := d.commentsSince
		comments, err := a.Client.CommentsSince(ctx, a.Owner, a.Repo, 0, since)
		if err != nil {
			return fmt.Errorf("poll comments: %w", err)
		}
		for _, c := range comments {
			d.commentsSince = latest(d.commentsSince, c.GetUpdatedAt().Time)
			n, err := strconv.Atoi(path.Base(c.GetIssueURL()))
			if err != nil {
				logr.Warnf("%s/%s: skipping comment %d, whose issue URL %q names no number", a.Owner, a.Repo, c.GetID(), c.GetIssueURL())
				continue
			}
			d.digest.comment(a.AppSlug, n, c)
			d.settingsComment(n, c) // for settingsRestore
			if s := d.snaps[n]; s != nil && commentChanged(s, c) {
				d.stale[n] = true
			}
		}
		if d.commentsSince.Equal(since) {
			break
		}
	}
	// Only now that the comments are in, as every one is on a start, can an
	// issue only the digest's title rule would take be judged (digestTake).
	d.digestTake(ctx)
	return nil
}

// leave drops what the daemon holds of issue n, its snapshot and all it
// derived from it, for an issue that left the pipeline: a closed one, or a
// digest, which is never in it.
func (d *Daemon) leave(n int) {
	delete(d.snaps, n)
	delete(d.inputs, n)
	delete(d.stale, n)
	delete(d.missing, n) // so a reopened issue starts with no strike
	delete(d.openErrs, n)
	d.digestRestartLeave(n)
	delete(d.digestCache, n) // a closed issue has nothing waiting
	delete(d.assignManaged, n)
	delete(d.prOf, n)
	delete(d.prDirt, n)
	delete(d.prJudged, n)
	d.Step.forgetLabels(n)
}

// changed reports whether the listed issue is newer than s, or s is nil.
// GitHub's times are to the second, so at the same time it compares the
// title, body, type, labels, assignees and, if listed, the parent too.
func changed(s *github.Snapshot, is *gogithub.Issue) bool {
	if s == nil {
		return true
	}
	at := is.GetUpdatedAt().Time
	if !at.Equal(s.UpdatedAt) {
		return at.After(s.UpdatedAt)
	}
	// A label left out of s is no change: its issue is read again once it's
	// due (Applier.unexplainedDue), nor is the type it would give.
	var labels, names []string
	for _, l := range is.Labels {
		if !s.LeftOut[strings.ToLower(l.GetName())] {
			labels, names = append(labels, strings.ToLower(l.GetName())), append(names, l.GetName())
		}
	}
	typ := strings.ToLower(is.GetType().GetName())
	if typ == "" {
		typ = github.TypeOfLabels(names)
	}
	typeChanged := typ != s.Type
	if lo := s.TypeLeftOut; lo != nil {
		// Nor is an issue type left out of s, for the type that stands: its
		// issue is read again once it's due too. A change of the type label
		// an issue with no issue type takes its type from is a label change.
		typeChanged = !github.SameIssueType(is.GetType().GetName(), is.GetType().GetID(), lo.Name, lo.ID)
	}
	if is.GetTitle() != s.Title || typeChanged {
		return true
	}
	if is.ParentIssueURL != nil && parentOf(is.GetParentIssueURL()) != s.Parent {
		return true
	}
	if !assignSame(assignListed(is), s.Assignees) {
		return true
	}
	held := make([]string, 0, len(s.Labels))
	for _, l := range s.Labels {
		held = append(held, strings.ToLower(l))
	}
	slices.Sort(labels)
	slices.Sort(held)
	return is.GetBody() != s.Body || !slices.Equal(labels, held)
}

// commentChanged reports whether the listed comment is new to s, or newer
// than s has it, comparing the body at the same time as changed does.
func commentChanged(s *github.Snapshot, c *gogithub.IssueComment) bool {
	i := slices.IndexFunc(s.Comments, func(x github.Comment) bool { return x.ID == c.GetID() })
	if i < 0 {
		return true
	}
	at, held := c.GetUpdatedAt().Time, s.Comments[i]
	return at.After(held.UpdatedAt) || at.Equal(held.UpdatedAt) && c.GetBody() != held.Body
}

// parentOf is the number a parent_issue_url ends in, or 0 for none.
func parentOf(u string) int {
	n, err := strconv.Atoi(path.Base(u))
	if err != nil {
		return 0
	}
	return n
}

// gone reports whether err, from a request about one issue, says the issue
// was deleted (404 or 410) or transferred: a Snapshot, an assignee write
// (assignFailed), a close's judging (closingJudge) or a request about the
// digest (digestGone, and digestPinGone, which first sets apart the pin
// check's and the pin's NOT_FOUND and an HTTP status from /graphql). A
// failed visit, which may 404 on a deleted comment, marks the issue stale,
// so only Snapshot decides, and Iterate drops an issue only when two reads
// say so with no good read between.
//
// GitHub answers a transferred issue with a 301, which our client follows
// to the same host (github's sameHost), with a GET. So a transfer shows as
// the moved issue, which Snapshot, assignAnswer, digestMoved and github's
// PinIssue turn into github.ErrTransferred, or as the 404 of a path with
// no GET there. No go-github RedirectionError reaches here: go-github
// returns one only from its calls that don't follow redirects (archive and
// log downloads), which we don't use, or for a 3xx with no Location, which
// net/http doesn't follow and GitHub's transfer never sends. So gone
// doesn't look for one (#239), and such an error, if one came, would be an
// ordinary failure, read again rather than dropped.
func gone(err error) bool {
	var e *gogithub.ErrorResponse
	if errors.As(err, &e) && e.Response != nil {
		return e.Response.StatusCode == http.StatusNotFound || e.Response.StatusCode == http.StatusGone
	}
	return errors.Is(err, github.ErrTransferred)
}

// humanBlocked reports whether s, as its visit left it with its dirty
// content dirt, is a human task at needs-human (waitHumanTask) that an
// open issue blocks, for its item (waitInput.Blocked, SPEC §9.6, #287). It
// reads the blockers of such a task alone, with a conditional request, so
// an unchanged pass costs a 304, and any other issue costs none. A failed
// read is an error, and Iterate keeps the issue's last items, as for a
// failed step 1.
func (d *Daemon) humanBlocked(ctx context.Context, s *github.Snapshot, dirt Dirt) (bool, error) {
	st := d.Step
	if !waitHumanTask(state.Derive(s, st.AppSlug, dirt.Has)) {
		return false, nil
	}
	blockers, err := st.Client.Blockers(ctx, st.Owner, st.Repo, s.Number)
	if err != nil {
		return false, fmt.Errorf("the blockers of human task %s/%s#%d: %w", st.Owner, st.Repo, s.Number, err)
	}
	return slices.ContainsFunc(blockers, func(b github.Blocker) bool { return !b.Closed }), nil
}

func isNeedsHuman(label string) bool {
	stage, ok := state.ParseLabel(label)
	return ok && stage == state.NeedsHuman
}

// isRoundStage reports whether label is the stage label of clarifying or
// planning, where a 👍 on the latest interviewer or planner round answers
// it (AnswerByReaction, roundWaits).
func isRoundStage(label string) bool {
	stage, ok := state.ParseLabel(label)
	return ok && (stage == state.Clarifying || stage == state.Planning)
}

// isReview reports whether label is the stage label of spec-review or
// plan-review, where a 👍 on a revision approves it (ApproveByReaction).
func isReview(label string) bool {
	stage, ok := state.ParseLabel(label)
	return ok && (stage == state.SpecReview || stage == state.PlanReview)
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
