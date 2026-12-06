package github

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/issuedog/internal/evidence"
)

// clientEvidence is what the client keeps for its observations (SPEC §16,
// Self-evidence): what it has told its Observer of, the children the App
// created whose listings and label events are still to be observed, and
// the bodies the App patched with their title, whose next edit history is
// still to be observed.
type clientEvidence struct {
	mu       sync.Mutex
	toldMu   sync.Mutex
	told     map[evidence.Key]*toldSubjects // the newest subjects told of, by key
	children map[string]*createdChild       // by subject, owner/name#number in lower case
	patched  sync.Map                       // the App's login, by body node (NotePatch)
	runs     map[string]map[int64]*string   // the App's check runs known, by checkRunsKey: by ID, its external_id posted, nil if listed
	runKeys  toldSubjects                   // runs' keys, the newest maxTold of those made
}

// createdChild is a child the App created (CreateChild): where and when,
// with which labels and type, and what of it is observed already.
type createdChild struct {
	repo     string // owner/name, in lower case
	number   int
	at       time.Time
	labels   []string
	typ      string
	noParent bool // it's linked under no parent (NewChild.NoParent)
	polled   bool // a poll covering its creation listed it
	sub      bool // its parent's sub-issue list showed it
	listed   bool // new-issue-listed is observed
	labelled bool // create-writes-label-events is observed
}

// maxTold is how many subjects the client keeps, for each key, of those it
// told its Observer of: the newest, so a long-running daemon's memory
// doesn't grow with each subject it sees.
const maxTold = 1024

// toldSubjects is the newest subjects told of for one key, at most
// maxTold, the oldest forgotten first.
type toldSubjects struct {
	seen  map[string]bool
	order []string // in the order told, from next on once it holds maxTold
	next  int      // the oldest in order once it's full, forgotten next
}

// add adds subject, forgetting the oldest if it holds maxTold already, and
// reports whether it was new and whether it forgot one, and which.
func (t *toldSubjects) add(subject string) (added, forgot bool, oldest string) {
	if t.seen[subject] {
		return false, false, ""
	}
	if t.seen == nil {
		t.seen = map[string]bool{}
	}
	if len(t.order) < maxTold {
		t.order = append(t.order, subject)
	} else {
		forgot, oldest = true, t.order[t.next]
		delete(t.seen, oldest)
		t.order[t.next] = subject
		t.next = (t.next + 1) % maxTold
	}
	t.seen[subject] = true
	return true, forgot, oldest
}

// Observe tells c's Observer of key's observation about subject, such as
// an event's node ID, unless it told it of one already, or it has a record
// of key: a read the daemon makes on every pass reports each thing it sees
// once, and nothing once its key is recorded. It keeps only the newest
// maxTold subjects of each key, so a subject seen again after that many
// newer ones is told of again, which the Observer only logs, as a key's
// record is made once (SPEC §16). The daemon reports its own observations
// through it too.
func (c *Client) Observe(key evidence.Key, subject string, confirmed bool, summary string) {
	if c == nil || c.Observer == nil || c.recorded(key) {
		return
	}
	c.ev.toldMu.Lock()
	if c.ev.told == nil {
		c.ev.told = map[evidence.Key]*toldSubjects{}
	}
	t := c.ev.told[key]
	if t == nil {
		t = &toldSubjects{seen: map[string]bool{}}
		c.ev.told[key] = t
	}
	added, _, _ := t.add(subject)
	c.ev.toldMu.Unlock()
	if added {
		c.Observer.Observe(key, confirmed, summary)
	}
}

// recordedObserver is an Observer that can say which keys have a record,
// as evidence.Recorder can.
type recordedObserver interface {
	Recorded(key evidence.Key) bool
}

// recorded reports whether c's Observer has a record of key already. One
// that can't say has none.
func (c *Client) recorded(key evidence.Key) bool {
	r, ok := c.Observer.(recordedObserver)
	return ok && r.Recorded(key)
}

// issueSubject is the subject of an observation about issue number of
// repo, owner/name.
func issueSubject(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), number)
}

// evidenceCreated keeps is, the child the App filed in owner/repo, until
// what its listings and label events show is observed. An issue filed
// with no labels and no type, such as the digest, is no child.
func (c *Client) evidenceCreated(owner, repo string, is *gogithub.Issue, child NewChild) {
	if len(child.Labels) == 0 && child.Type == "" {
		return
	}
	c.ev.mu.Lock()
	defer c.ev.mu.Unlock()
	if c.ev.children == nil {
		c.ev.children = map[string]*createdChild{}
	}
	ch := &createdChild{repo: strings.ToLower(owner + "/" + repo), number: is.GetNumber(), at: is.GetCreatedAt().Time,
		labels: child.Labels, typ: child.Type, noParent: child.NoParent}
	c.ev.children[issueSubject(ch.repo, ch.number)] = ch
}

// evidenceListed observes new-issue-listed of each child the App created
// in owner/repo that issues, a listing of those updated since since,
// covers: it's refuted if the listing leaves it out. A child linked under
// no parent has no sub-issue list to show it, so once a covering poll
// lists it, its listing has nothing left to observe, and the poll alone
// doesn't confirm it.
func (c *Client) evidenceListed(owner, repo string, since time.Time, issues []*gogithub.Issue) {
	numbers := map[int]bool{}
	for _, is := range issues {
		numbers[is.GetNumber()] = true
	}
	c.evidenceChildren(func(ch *createdChild, tell func(evidence.Key, bool, string)) {
		switch {
		case ch.repo != strings.ToLower(owner+"/"+repo) || ch.listed || since.After(ch.at):
		case numbers[ch.number]:
			ch.polled, ch.listed = true, ch.noParent
		default:
			ch.listed = true
			tell("new-issue-listed", false, fmt.Sprintf("a poll since %s, before a child's creation at %s, didn't list it",
				since.UTC().Format(time.RFC3339), ch.at.UTC().Format(time.RFC3339)))
		}
	})
}

// evidenceSubIssues observes what subs, a sub-issue list, shows: whether
// each closed one has its state_reason, and each child the App created
// that it lists.
func (c *Client) evidenceSubIssues(subs []*gogithub.Issue) {
	shown := map[string]bool{}
	for _, is := range subs {
		_, repo, _ := strings.Cut(is.GetRepositoryURL(), "/repos/")
		subject := issueSubject(repo, is.GetNumber())
		shown[subject] = true
		if is.GetState() == "closed" {
			c.Observe("sub-issues-state-reason", subject, is.GetStateReason() != "",
				fmt.Sprintf("a sub-issue list gave a closed child the state_reason %q", is.GetStateReason()))
		}
	}
	c.evidenceChildren(func(ch *createdChild, _ func(evidence.Key, bool, string)) {
		ch.sub = ch.sub || shown[issueSubject(ch.repo, ch.number)]
	})
}

// evidenceLabels observes create-writes-label-events of a child the App
// created in owner/repo, the first time its timeline, events, is read:
// whether each label it was created with has a labeled event of the App's,
// app its login, and its type an issue_type_added event of the App's.
func (c *Client) evidenceLabels(owner, repo string, number int, events []*issueTypeRevertEvent, app string) {
	c.evidenceChildren(func(ch *createdChild, tell func(evidence.Key, bool, string)) {
		if ch.repo != strings.ToLower(owner+"/"+repo) || ch.number != number || ch.labelled {
			return
		}
		ch.labelled = true
		var missing []string
		for _, l := range ch.labels {
			if !appEvent(events, app, "labeled", l) {
				missing = append(missing, "a label")
			}
		}
		if ch.typ != "" && !appEvent(events, app, "issue_type_added", "") {
			missing = append(missing, "its issue type")
		}
		summary := fmt.Sprintf("a created child showed the App's event for each of its %d labels and its type", len(ch.labels))
		if len(missing) > 0 {
			summary = "a created child showed no event of the App's for " + strings.Join(missing, ", ")
		}
		tell("create-writes-label-events", len(missing) == 0, summary)
	})
}

// appEvent reports whether one of events is the App's, app its login, of
// type event, with label, if that's set.
func appEvent(events []*issueTypeRevertEvent, app, event, label string) bool {
	for _, e := range events {
		if a := e.GetActor(); a.GetType() == "Bot" && a.GetLogin() == app && e.GetEvent() == event &&
			(label == "" || strings.EqualFold(e.GetLabel().GetName(), label)) {
			return true
		}
	}
	return false
}

// evidenceChildren runs do on each child kept, and observes of it what do
// tells, and new-issue-listed once a covering poll and its parent's
// sub-issue list have both shown it, then forgets each child with nothing
// left to observe. It observes after it lets go of the lock.
func (c *Client) evidenceChildren(do func(ch *createdChild, tell func(key evidence.Key, confirmed bool, summary string))) {
	var told []func()
	c.ev.mu.Lock()
	for k, ch := range c.ev.children {
		tell := func(key evidence.Key, confirmed bool, summary string) {
			told = append(told, func() { c.Observe(key, k, confirmed, summary) })
		}
		do(ch, tell)
		if !ch.listed && ch.polled && ch.sub {
			ch.listed = true
			tell("new-issue-listed", true, "the poll after a child's creation listed it, and its parent's sub-issue list showed it")
		}
		if ch.listed && ch.labelled {
			delete(c.ev.children, k)
		}
	}
	c.ev.mu.Unlock()
	for _, t := range told {
		t()
	}
}

// NotePatch tells c that the App, app its login, just patched the title
// and body of the issue whose body has node ID node, in one request, so
// the next History read of it observes patch-title-body-edit.
func (c *Client) NotePatch(node, app string) {
	if node != "" {
		c.ev.patched.Store(node, app)
	}
}

// evidenceHistory observes patch-title-body-edit of each body in read,
// histories oldest first, that NotePatch named: whether its newest entry
// names the App.
func (c *Client) evidenceHistory(read map[string][]Edit) {
	for node, h := range read {
		app, ok := c.ev.patched.LoadAndDelete(node)
		if !ok {
			continue
		}
		by := "nobody"
		if len(h) > 0 && h[len(h)-1].By.Login == app {
			by = "the App"
		} else if len(h) > 0 && h[len(h)-1].By.Login != "" {
			by = "another login"
		}
		c.Observe("patch-title-body-edit", node, by == "the App", "the edit history after the App's one patch of title and body had a newest entry naming "+by)
	}
}

// evidenceTypeRemoved observes issue-type-removed-shape of e, if it's an
// issue_type_removed event: whether it carries only prev_issue_type, or
// issue_type too, by its name.
func (c *Client) evidenceTypeRemoved(e *issueTypeRevertEvent) {
	subject := strconv.FormatInt(e.GetID(), 10)
	switch {
	case e.GetEvent() != "issue_type_removed":
	case e.IssueType != nil:
		c.Observe("issue-type-removed-shape", subject, false,
			fmt.Sprintf("an issue_type_removed event carried issue_type %q beside prev_issue_type", e.IssueType.GetName()))
	case e.PrevIssueType != nil:
		c.Observe("issue-type-removed-shape", subject, true, "an issue_type_removed event carried only prev_issue_type")
	}
}
