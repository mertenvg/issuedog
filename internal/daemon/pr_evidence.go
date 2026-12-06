package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/repo"
)

// prEvidence is what the daemon keeps, in memory alone, for the
// observations it settles by matching what it did with what it reads
// later (SPEC §16): each from a read, a write or the bare clone it makes
// anyway, never a request of its own, through the client's Observe.
type prEvidence struct {
	listed   map[int]time.Time  // each PR this pass's poll listed changed, to its updated_at before
	found    map[int][]prFind   // finds kept for the next poll, by PR (prFound)
	squashed map[int]prSquash   // the App's squash merges, by PR, till it's read merged
	unsynced map[int]prUnsynced // those read merged before the bare clone had their commit, by PR
	refused  map[int]prRefused  // the merges GitHub refused, by PR, till its next listing
	ff       map[int]bool       // conflict bugs' PRs fast-forwarded, till their next listing or read
}

// prFind is a review or a new head found on a PR: its key and subject.
type prFind struct{ Key, Subject string }

// prSquash is the App's squash merge of task Task's PR at Head onto Tip,
// Branch's tip, as Commit.
type prSquash struct {
	Task                      int
	Head, Tip, Branch, Commit string
}

// prUnsynced is the App's squash merge of a PR read merged, with Named,
// the read's merge_commit_sha, and App, whether the App merged it, while
// the bare clone lacked the squash commit, and Syncs, how many syncs since
// still lacked it (prUnsyncedEvidence).
type prUnsynced struct {
	prSquash
	Named string
	App   bool
	Syncs int
}

// maxUnsyncedSyncs is how many syncs a squash commit the bare clone lacked
// at its PR's merged read is waited for: a story branch deleted, or moved
// past it by force, may never bring it.
const maxUnsyncedSyncs = 16

// prRefused is GitHub's refusal of a PR's merge: its status, and when.
type prRefused struct {
	Status int
	At     time.Time
}

// keep sets k to v in m, making m first if it's nil.
func keep[K comparable, V any](m *map[K]V, k K, v V) {
	if *m == nil {
		*m = map[K]V{}
	}
	(*m)[k] = v
}

// prFound observes key, review-moves-pr-updated or push-moves-pr-updated,
// of subject, a review submitted at at, or a new head, with no at, found
// on p, as last listed: confirmed when this pass's poll listed p past a
// listing before, and at, if known, is between the two. One past p's
// listing, or on a pass whose poll didn't list p, waits for the next poll
// (prPolled). One from before the last listing is no new find.
func (d *Daemon) prFound(p listedPR, key, subject string, at time.Time) {
	prev, listed := d.prEv.listed[p.Number]
	if !listed {
		prev = p.UpdatedAt
	}
	switch {
	case prev.IsZero() || !at.IsZero() && !at.After(prev):
	case listed && !at.After(p.UpdatedAt):
		d.Step.Client.Observe(evidence.Key(key), subject, true, "a find on a pass whose poll listed the PR was after the listing before")
	default:
		keep(&d.prEv.found, p.Number, append(d.prEv.found[p.Number], prFind{key, subject}))
	}
}

// prPolled observes, once a poll lists the PRs, each find kept for it
// (prFound), confirmed if it listed the find's PR, and refutes
// story-merge-no-close of each squash merge whose task it listed closed.
func (d *Daemon) prPolled() {
	c := d.Step.Client
	for pr, finds := range d.prEv.found {
		_, listed := d.prEv.listed[pr]
		for _, f := range finds {
			c.Observe(evidence.Key(f.Key), f.Subject, listed, fmt.Sprintf("a find on a PR its poll didn't list was listed by the next poll %t", listed))
		}
	}
	d.prEv.found = nil
	for pr, sq := range d.prEv.squashed {
		if d.closedListed[sq.Task] {
			delete(d.prEv.squashed, pr)
			c.Observe("story-merge-no-close", strconv.Itoa(pr), false, "after the App's squash merge into a story branch, the task was listed closed")
		}
	}
}

// prListed keeps p, a PR the poll listed, old before, for prFound, and
// observes merge-closed-405 of a merge GitHub refused after p closed,
// confirmed by a 405 and refuted by a 409, and refutes
// ff-push-marks-merged of a fast-forwarded one listed open.
func (d *Daemon) prListed(p, old listedPR) {
	c, subject := d.Step.Client, strconv.Itoa(p.Number)
	if !p.UpdatedAt.Equal(old.UpdatedAt) {
		keep(&d.prEv.listed, p.Number, old.UpdatedAt)
	}
	if r, ok := d.prEv.refused[p.Number]; ok && !p.Open && p.ClosedAt.Before(r.At) {
		c.Observe("merge-closed-405", subject, r.Status == http.StatusMethodNotAllowed, fmt.Sprintf("the App's merge of a closed PR answered %d", r.Status))
	}
	if d.prEv.ff[p.Number] && p.Open {
		c.Observe("ff-push-marks-merged", subject, false, "after the fast-forward push of a conflict bug's head, its PR was listed open")
		delete(d.prEv.ff, p.Number)
	}
	delete(d.prEv.refused, p.Number)
}

// prMergeRefusal keeps err, GitHub's 409 or 405 to the merge of PR pr at
// the head its read just before gave, for prListed, and confirms
// merge-sha-409 by a 409 that isn't for a base that moved.
func (d *Daemon) prMergeRefusal(pr int, err error) {
	var er *gogithub.ErrorResponse
	if !errors.As(err, &er) || er.Response == nil {
		return
	}
	if errors.Is(err, github.ErrHeadMoved) && !strings.HasPrefix(er.Message, "Base branch") {
		d.Step.Client.Observe("merge-sha-409", strconv.Itoa(pr), true, "the App's merge at a head the PR moved past answered 409")
	}
	keep(&d.prEv.refused, pr, prRefused{Status: er.Response.StatusCode, At: d.Step.Client.Now()})
}

// prMergedEvidence observes what mg, a task's PR read once it's listed
// merged, shows of the App's merge: ff-push-marks-merged for a conflict
// bug's fast-forward, and for a squash, story-merge-no-close,
// merge-sha-409, refuted by a merge at a head it had moved past, and from
// the bare clone, merge-result-shape and, for a head based on the tip,
// squash-tree (prSquashEvidence). A squash commit the bare clone lacks, as
// when the sync didn't bring it, waits for the syncs after
// (prUnsyncedEvidence). A failed read of the bare clone observes nothing.
func (d *Daemon) prMergedEvidence(ctx context.Context, mg prMerge) {
	c, pr, subject := d.Step.Client, mg.PR, strconv.Itoa(mg.PR.Number)
	if d.prEv.ff[pr.Number] {
		c.Observe("ff-push-marks-merged", subject, mg.App, fmt.Sprintf("after the fast-forward push of a conflict bug's head, its PR read merged by the App %t", mg.App))
	}
	sq, ok := d.prEv.squashed[pr.Number]
	delete(d.prEv.ff, pr.Number)
	delete(d.prEv.squashed, pr.Number)
	switch {
	case !ok:
		return
	case pr.Base == sq.Branch:
		c.Observe("story-merge-no-close", subject, true, "after the App's squash merge into a story branch, the task stayed open, and the PR read merged into it")
	}
	if pr.HeadSHA != sq.Head {
		c.Observe("merge-sha-409", subject, false, "the App's merge at a head the PR moved past merged it")
	}
	u := prUnsynced{prSquash: sq, Named: pr.MergeCommitSHA, App: mg.App}
	if has, err := d.Clone.HasCommit(ctx, sq.Commit); err == nil && !has {
		keep(&d.prEv.unsynced, pr.Number, u)
		return
	}
	d.prSquashEvidence(ctx, pr.Number, u)
}

// prUnsyncedEvidence observes, after a sync, each squash merge read
// merged before the bare clone had its commit (prMergedEvidence) that it
// has now (prSquashEvidence). One it still lacks waits for the next sync,
// and is dropped, observing nothing, after maxUnsyncedSyncs of them.
func (d *Daemon) prUnsyncedEvidence(ctx context.Context) {
	for pr, u := range d.prEv.unsynced {
		has, err := d.Clone.HasCommit(ctx, u.Commit)
		switch u.Syncs++; {
		case err == nil && has:
			d.prSquashEvidence(ctx, pr, u)
		case u.Syncs < maxUnsyncedSyncs:
			d.prEv.unsynced[pr] = u
			continue
		}
		delete(d.prEv.unsynced, pr)
	}
}

// prSquashEvidence observes, of u, the App's squash merge of PR pr, read
// merged, what the bare clone shows: merge-result-shape and, for a head
// based on the tip, squash-tree. A failed read of the bare clone observes
// nothing.
func (d *Daemon) prSquashEvidence(ctx context.Context, pr int, u prUnsynced) {
	c, subject := d.Step.Client, strconv.Itoa(pr)
	parent, err := d.Clone.Resolve(ctx, u.Commit+"^")
	if _, second := d.Clone.Resolve(ctx, u.Commit+"^2"); err == nil {
		only, named := parent == u.Tip && second != nil, u.Named == u.Commit
		c.Observe("merge-result-shape", subject, only && named && u.App, fmt.Sprintf("the App's squash merge answered a commit whose only parent is the story branch's tip %t, "+
			"which the PR read again names as merge_commit_sha %t, merged by the App %t", only, named, u.App))
	}
	changes, err := d.Clone.Changes(ctx, u.Head, u.Commit, false)
	if based, aerr := d.Clone.IsAncestor(ctx, u.Tip, u.Head); err == nil && aerr == nil && based {
		c.Observe("squash-tree", subject, len(changes) == 0, fmt.Sprintf("the squash commit of a head based on the tip differs from the head's tree in %d files", len(changes)))
	}
}

// push pushes sha to branch, leased at old (repo.Repo.Push), and observes
// lease-push-stale, confirmed by a stale lease, and app-bypass-create for
// a branch it creates, lease-push-ff for story, a story branch's
// fast-forward, or app-bypass-force for an old not in sha's history, each
// confirmed once it lands and refuted by the remote's refusal.
func (d *Daemon) push(ctx context.Context, token, sha, branch, old string, story bool) error {
	key := evidence.Key("")
	switch forward, err := d.Clone.IsAncestor(ctx, old, sha); {
	case old == "":
		key = "app-bypass-create"
	case story:
		key = "lease-push-ff"
	case err == nil && !forward:
		key = "app-bypass-force"
	}
	err := d.Clone.Push(ctx, token, sha, branch, old)
	switch c, subject := d.Step.Client, branch+" "+old+" "+sha; {
	case errors.Is(err, repo.ErrPushStale):
		c.Observe("lease-push-stale", subject, true, "a push leased at a tip the branch moved from was refused as stale")
	case key != "" && (err == nil || errors.Is(err, repo.ErrPushRefused)):
		c.Observe(key, subject, err == nil, fmt.Sprintf("the App's push of one of its branches landed %t, or the remote refused it", err == nil))
	}
	return err
}

// prReopened observes, of the App's reopen of PR pr, closed at head, its
// branch at tip, answered with err: reopen-forced-422 for a branch pushed
// past head by force, and reopen-moved-ok for one that moved on, each
// confirmed by the answer it expects. A head the bare clone lacks or
// the branch is still at observes nothing.
func (d *Daemon) prReopened(ctx context.Context, pr int, head, tip string, err error) {
	moved, aerr := d.Clone.IsAncestor(ctx, head, tip)
	refused, key := errors.Is(err, github.ErrReopenRefused), evidence.Key("reopen-forced-422")
	if moved {
		key = "reopen-moved-ok"
	}
	if aerr == nil && head != tip && (err == nil || refused) {
		d.Step.Client.Observe(key, strconv.Itoa(pr)+" "+tip, refused != moved, fmt.Sprintf("reopening a PR whose branch moved on %t was refused %t", moved, refused))
	}
}

// prAutoDeleted observes auto-delete-head-branch of task n's branch, once
// a trusted user, trusted, merged its PR: confirmed when it was gone, at
// the sync or to the App's delete, refuted when the delete removed it.
func (d *Daemon) prAutoDeleted(n int, trusted, gone bool) {
	if trusted {
		d.Step.Client.Observe("auto-delete-head-branch", strconv.Itoa(n), gone, fmt.Sprintf("after a trusted user's merge, the task's branch was gone before the App's delete %t", gone))
	}
}
