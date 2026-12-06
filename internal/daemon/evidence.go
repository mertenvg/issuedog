package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/state"
)

// Self-evidence's records (SPEC §16, §9.4's "Evidence comments") are the
// App's evidence comments on the evidence issue: one per pass that has
// records to write, read back after each poll, so a key recorded before a
// restart isn't recorded again. Only a repo whose main has a SPEC.md with a
// section 16 gets them: on any other, the records are only logged.
//
// The evidence issue is the App's issue, titled evidenceTitle, whose body
// has its identity marker in a version the App wrote, found as the digest
// is (digestState.listed, digestTake), and like the digest never in the
// pipeline. It's created with the first record to post, and closed as
// completed, so it's not in the owner's open list: the App never reopens
// it, and posts on it closed. The lowest numbered is the one posted on.
const (
	evidenceTitle = "issuedog evidence"
	evidenceBody  = "issuedog posts here, one comment per pass, what it first observes of the open items in SPEC.md's section 16. " +
		"It keeps this issue closed, and each comment's cc line notifies you.\n\n<!-- issuedog:evidence-issue -->"
)

// evidenceIdentity reports whether m is the evidence issue's identity
// marker.
func evidenceIdentity(m github.Marker) bool { return m.Kind == "evidence-issue" }

// evidenceMarkedBody reports whether is, as listed, has the evidence
// issue's identity marker in its body, whoever put it there.
func evidenceMarkedBody(is *gogithub.Issue) bool {
	return slices.ContainsFunc(github.ParseMarkers(is.GetBody()), evidenceIdentity)
}

// evidenceFound records issue n as an evidence issue, open or not.
func (g *digestState) evidenceFound(n int, open bool) {
	if g.evIssues == nil {
		g.evIssues = map[int]bool{}
	}
	g.evIssues[n] = open
}

// evidenceIssue returns the evidence issue posted on, the lowest numbered,
// or 0 for none.
func (g *digestState) evidenceIssue() int {
	if nums := slices.Sorted(maps.Keys(g.evIssues)); len(nums) > 0 {
		return nums[0]
	}
	return 0
}

// digestEvidence is an evidence comment of the App's: the issue it's on,
// when it was created, the keys it records as confirmed and as refuted,
// the bug each refutation filed, each key's summary as its line shows it,
// and whether it was edited, which makes it count for nothing (SPEC §9.4).
type digestEvidence struct {
	issue              int
	at                 time.Time
	confirmed, refuted []evidence.Key
	bugs               map[evidence.Key]int
	summaries          map[evidence.Key]string
	edited             bool
}

// evidenceLineRE is a record's line in an evidence comment
// (evidenceRenderLine): its key, and its summary, as escaped there.
var evidenceLineRE = regexp.MustCompile("^- \\*\\*.*\\*\\*, `([a-z0-9-]+)`: (?:Confirmed|Refuted)(?:\\. (.*))? \\(\\d{4}-\\d{2}-\\d{2}\\)(?:, filed as #\\d+)?$")

// evidenceRead reads m, the evidence marker of a comment on issue n,
// created at, edited or not, and body, its text, for each record's
// summary (evidenceLineRE). A key that doesn't decode, and a bug that
// names no number, are left out.
func evidenceRead(n int, m github.Marker, body string, edited bool, at time.Time) digestEvidence {
	e := digestEvidence{issue: n, at: at, edited: edited, bugs: map[evidence.Key]int{}, summaries: map[evidence.Key]string{},
		confirmed: evidenceKeys(m.Fields["confirmed"]), refuted: evidenceKeys(m.Fields["refuted"])}
	for _, line := range strings.Split(body, "\n") {
		if l := evidenceLineRE.FindStringSubmatch(line); l != nil {
			e.summaries[evidence.Key(l[1])] = l[2]
		}
	}
	for _, pair := range strings.Split(m.Fields["bugs"], ",") {
		i := strings.LastIndexByte(pair, ':')
		if i < 0 {
			continue
		}
		keys := evidenceKeys(pair[:i])
		if bug, err := strconv.Atoi(pair[i+1:]); err == nil && bug > 0 && len(keys) == 1 {
			e.bugs[keys[0]] = bug
		}
	}
	return e
}

// evidenceKeys decodes list, a marker's comma-separated keys, each as
// github.EncodeValue wrote it.
func evidenceKeys(list string) []evidence.Key {
	var keys []evidence.Key
	for _, v := range strings.Split(list, ",") {
		if k, err := github.DecodeValue(v); err == nil && k != "" {
			keys = append(keys, evidence.Key(k))
		}
	}
	return keys
}

// evidenceKnown returns the records the App's never-edited evidence
// comments on the issues nums hold, the oldest comment's first, so a key
// two of them name is the older's. A record's time is its comment's, and
// its summary is its line's, as escaped there, which the spec task quotes
// (evidenceSpecTask): a comment nobody edited is all the App's text.
func (g *digestState) evidenceKnown(nums ...int) []evidence.Record {
	ids := slices.SortedFunc(maps.Keys(g.evidence), func(a, b int64) int {
		return cmp.Or(g.evidence[a].at.Compare(g.evidence[b].at), cmp.Compare(a, b))
	})
	seen := map[evidence.Key]bool{}
	var out []evidence.Record
	for _, id := range ids {
		c := g.evidence[id]
		if !slices.Contains(nums, c.issue) || c.edited {
			continue
		}
		add := func(keys []evidence.Key, result evidence.Result) {
			for _, k := range keys {
				if !seen[k] {
					seen[k] = true
					out = append(out, evidence.Record{Key: k, Result: result, Summary: c.summaries[k], At: c.at, Bug: c.bugs[k]})
				}
			}
		}
		add(c.confirmed, evidence.Confirmed)
		add(c.refuted, evidence.Refuted)
	}
	return out
}

// evidenceSpecRead finds, once per reload, from the clone just synced,
// whether main's SPEC.md has a section 16, a line that starts "## 16.",
// which self-evidence runs only with. A read that fails for any reason but
// a missing file is logged, and the last answer stays. With no recorder,
// it reads nothing. It keeps the text, for the issues self-evidence files.
func (d *Daemon) evidenceSpecRead(ctx context.Context) {
	if d.Step.Evidence == nil {
		return
	}
	text, err := d.Clone.ReadFile(ctx, "SPEC.md")
	if err != nil && !errors.Is(err, repo.ErrNotFound) && !errors.Is(err, repo.ErrNotFile) {
		logr.Errorf("reading %s/%s's SPEC.md from main failed, so whether it has a section 16 stays as last read: %v", d.Step.Owner, d.Step.Repo, err)
		return
	}
	has := slices.ContainsFunc(strings.Split(string(text), "\n"), func(line string) bool { return strings.HasPrefix(line, "## 16.") })
	d.evidenceSpec.read, d.evidenceSpec.has, d.evidenceSpec.text = true, has, string(text)
}

// evidenceLoad loads into the recorder, after a poll, the records the
// evidence comments hold (evidenceRecords), on a repo self-evidence runs
// on. So a key recorded before a restart isn't recorded again, and one
// whose comment on the evidence issue was edited counts for nothing, and
// is recorded again at its next observation. Records still to write stay,
// but for one a comment records already, as after a post whose answer was
// lost (evidence's Recorder.Load). The digest's evidence comments, which
// the App posted there before it had an evidence issue, are read once per
// start, at the first poll that finds a digest, and never again. After the
// start's first poll it logs the recorder's status, once.
func (d *Daemon) evidenceLoad() {
	rec, g := d.Step.Evidence, &d.digest
	if rec == nil {
		return
	}
	if nums := slices.Sorted(maps.Keys(g.issues)); len(nums) > 0 && !d.evidenceDigestRead {
		d.evidenceOnDigest, d.evidenceDigestRead = g.evidenceKnown(nums[0]), true
	}
	if d.evidenceSpec.has {
		rec.Load(d.evidenceRecords())
	}
	if !d.evidenceStarted {
		d.evidenceStarted = true
		rec.LogStatus(fmt.Sprintf("%s/%s: ", d.Step.Owner, d.Step.Repo))
	}
}

// evidenceRecords returns the records the App's never-edited evidence
// comments hold: those on the digest, as read once on this start
// (evidenceLoad), then those on the evidence issue, and on each one this
// start dropped as gone (evidencePost), whose keys they don't hold. So an
// evidence issue deleted or transferred, and the one created in its
// place, which holds none of its comments, make none of its keys
// unobserved again till a restart (#1061), as a dropped digest keeps its
// digest-new comments (digestDrop).
func (d *Daemon) evidenceRecords() []evidence.Record {
	out := slices.Clone(d.evidenceOnDigest)
	nums := slices.Collect(maps.Keys(d.digest.evGone))
	if n := d.digest.evidenceIssue(); n != 0 {
		nums = append(nums, n)
	}
	for _, r := range d.digest.evidenceKnown(nums...) {
		if !slices.ContainsFunc(out, func(o evidence.Record) bool { return o.Key == r.Key }) {
			out = append(out, r)
		}
	}
	return out
}

// evidencePass keeps the evidence issue, if Daemon.Digest is set: it
// closes one found open, as after a crash between its create and its
// close, posts the pass's new records (evidencePost), then files the spec
// task, if one is due (evidenceSpecTask). An unchanged pass makes no
// request: the poll has already listed it.
func (d *Daemon) evidencePass(ctx context.Context) error {
	if !d.Digest {
		return nil
	}
	var errs []error
	if n := d.digest.evidenceIssue(); n != 0 && d.digest.evIssues[n] {
		errs = append(errs, d.evidenceClose(ctx, n))
	}
	errs = append(errs, d.evidencePost(ctx))
	d.evidenceSpecTask(ctx)
	return errors.Join(errs...)
}

// evidenceClose closes evidence issue n as completed, and records it
// closed.
func (d *Daemon) evidenceClose(ctx context.Context, n int) error {
	a := d.Step.Applier
	if err := a.Client.CloseIssue(ctx, a.Owner, a.Repo, n); err != nil {
		return fmt.Errorf("close the evidence issue: %w", err)
	}
	d.digest.evIssues[n] = false
	logr.Infof("closed %s/%s#%d, the evidence issue", a.Owner, a.Repo, n)
	return nil
}

// evidencePost writes the recorder's pending records on the evidence
// issue: in one comment (evidenceRender), recorded at once, as the poll
// would, so a replay in the same pass posts nothing again, then marked
// written, and the recorder's status logged. With no evidence issue, it
// creates one, then closes it, before the post: but not while an issue
// with its identity marker is held for its edit history's read, which
// may be the evidence issue (digestTake), so there's never a second one.
// A post that fails is logged, and its records stay pending for the next
// pass; one that finds the evidence issue gone, deleted or transferred,
// drops it, its records kept (evidenceRecords), and every issue is listed
// again, to find it or create another. On a repo whose main has no SPEC.md with a section 16, each is
// logged and marked written, and nothing is posted; before main's SPEC.md
// is first read, nothing is done. A refutation of a relied-on item gets
// its bug first (evidenceBugs).
func (d *Daemon) evidencePost(ctx context.Context) error {
	a, g, rec := d.Step.Applier, &d.digest, d.Step.Evidence
	if rec == nil || !d.evidenceSpec.read {
		return nil
	}
	pending := rec.Pending()
	if len(pending) == 0 {
		return nil
	}
	if !d.evidenceSpec.has {
		for _, r := range pending {
			logr.Infof("%s/%s: evidence: %s %s, not posted, as main's SPEC.md has no section 16: %s", a.Owner, a.Repo, r.Key, r.Result, r.Summary)
		}
		rec.Written(evidenceKeysOf(pending))
		return nil
	}
	if pending = d.evidenceBugs(ctx, pending); len(pending) == 0 {
		return nil
	}
	var notify []string
	if d.Config != nil {
		notify = d.Config.Notify
	}
	text, k, err := evidenceRender(pending, notify)
	if err != nil {
		logr.Errorf("the evidence records on %s/%s can't be written, so they stay to write: %v", a.Owner, a.Repo, err)
		return nil
	}
	n, closeErr := g.evidenceIssue(), error(nil)
	if n == 0 {
		if slices.ContainsFunc(slices.Collect(maps.Values(g.titled)), evidenceMarkedBody) {
			logr.Debugf("%s/%s has no evidence issue, and none is created while an issue with its identity marker waits for its edit history's read", a.Owner, a.Repo)
			return nil
		}
		if n, err = a.Client.CreateIssue(ctx, a.Owner, a.Repo, evidenceTitle, evidenceBody); err != nil {
			return fmt.Errorf("create the evidence issue: %w", err)
		}
		logr.Infof("created the evidence issue, %s/%s#%d", a.Owner, a.Repo, n)
		g.evidenceFound(n, true)
		closeErr = d.evidenceClose(ctx, n) // a later pass closes it, if this fails
	}
	c, resp, err := a.Client.Issues.CreateComment(ctx, a.Owner, a.Repo, n, gogithub.IssueCommentRequest{Body: text})
	if moved := digestMoved(a, resp, nil); moved != nil {
		err = moved // a redirected POST posted nothing, as for digestAnnounce
	}
	if gone(err) {
		logr.Warnf("%s/%s#%d, the evidence issue, is gone, so it's dropped, and every issue is listed again to find or create one: %v", a.Owner, a.Repo, n, err)
		delete(g.evIssues, n)
		if g.evGone == nil {
			g.evGone = map[int]bool{}
		}
		g.evGone[n] = true
		d.issuesSince = time.Time{}
	}
	if err != nil {
		logr.Errorf("posting %s on %s/%s#%d, the evidence issue, failed, so they're posted on a later pass: %v", waitCount(k, "evidence record"), a.Owner, a.Repo, n, err)
		return closeErr
	}
	g.record(c.GetID(), n, github.ParseMarkers(text), text, false, c.GetCreatedAt().Time)
	rec.Written(evidenceKeysOf(pending[:k]))
	logr.Infof("wrote %s on %s/%s#%d, the evidence issue, in comment %d", waitCount(k, "evidence record"), a.Owner, a.Repo, n, c.GetID())
	rec.LogStatus(fmt.Sprintf("%s/%s: ", a.Owner, a.Repo))
	return closeErr
}

// evidenceKeysOf returns the keys of records, in order.
func evidenceKeysOf(records []evidence.Record) []evidence.Key {
	keys := make([]evidence.Key, len(records))
	for i, r := range records {
		keys[i] = r.Key
	}
	return keys
}

// evidenceRender renders the comment that writes records (SPEC §9.4,
// "Evidence comments"), and how many of them it holds: a line for each,
// with its spec item, key, result, summary and date (evidenceRenderLine),
// then the cc line for notify, then an evidence marker naming their keys
// by result, and each bug filed. If it would go over digestRenderLimit,
// the last records are left out of the list and the marker both, and a
// line says so: they stay pending, for the next pass's comment.
func evidenceRender(records []evidence.Record, notify []string) (string, int, error) {
	lines := make([]string, len(records))
	for i, r := range records {
		lines[i] = evidenceRenderLine(r)
	}
	// The marker is formatted with one record at least, so k = 0 is sized
	// with one too much, rather than failing.
	var ferr error
	render := func(k int) string {
		marker, err := github.FormatMarker(evidenceMarker(records[:max(k, 1)]))
		if err != nil {
			ferr = cmp.Or(ferr, err)
			return ""
		}
		list := strings.Join(lines[:k], "\n")
		if k < len(records) {
			list += fmt.Sprintf("\n\n…and %d more, which I'll record in the next comment.", len(records)-k)
		}
		parts := append([]string{"First observed of the open items in SPEC.md's section 16:", list}, ccLines(notify)...)
		return strings.Join(append(parts, marker), "\n\n")
	}
	k := digestRenderFit(len(records), render)
	text := render(k)
	switch {
	case ferr != nil:
		return "", 0, fmt.Errorf("write %s: %w", waitCount(len(records), "evidence record"), ferr)
	case k == 0:
		return "", 0, fmt.Errorf("write %s: the first, %s, doesn't fit in a comment", waitCount(len(records), "evidence record"), records[0].Key)
	}
	return text, k, nil
}

// evidenceRenderLine renders r's line: its spec item's heading, its key,
// its result, its summary, which the daemon took from what GitHub or
// Claude Code gave, so it's made safe as agent text is, its date, by UTC,
// and the bug it filed, if any.
func evidenceRenderLine(r evidence.Record) string {
	item, _ := evidence.Lookup(r.Key)
	result := "Confirmed"
	if r.Result == evidence.Refuted {
		result = "Refuted"
	}
	line := fmt.Sprintf("- **%s**, `%s`: %s", item.Section, r.Key, result)
	if s := github.Escape(inline(r.Summary)); s != "" {
		line += ". " + s
	}
	line += " (" + r.At.UTC().Format(time.DateOnly) + ")"
	if r.Bug != 0 {
		line += fmt.Sprintf(", filed as #%d", r.Bug)
	}
	return line
}

// evidenceMarker is the evidence marker naming records' keys, each as
// github.EncodeValue writes it: the confirmed ones, the refuted ones, and
// each with a bug as "<key>:<n>". A list with none is left out, as a
// marker can't hold an empty value.
func evidenceMarker(records []evidence.Record) github.Marker {
	var confirmed, refuted, bugs []string
	for _, r := range records {
		k := github.EncodeValue(string(r.Key))
		if r.Result == evidence.Refuted {
			refuted = append(refuted, k)
		} else {
			confirmed = append(confirmed, k)
		}
		if r.Bug != 0 {
			bugs = append(bugs, fmt.Sprintf("%s:%d", k, r.Bug))
		}
	}
	fields := map[string]string{}
	for name, list := range map[string][]string{"confirmed": confirmed, "refuted": refuted, "bugs": bugs} {
		if len(list) > 0 {
			fields[name] = strings.Join(list, ",")
		}
	}
	return github.Marker{Kind: "evidence", Fields: fields}
}

// evidenceFind finds the open issue with the App's origin
// evidence=<origin>, a key's bug or "spec", the lowest numbered, among the
// snapshots held, at no request, as failureFind does: the poll holds each
// open issue, and one filed is read in the next pass (Daemon.reread).
func (d *Daemon) evidenceFind(origin string) (*github.Snapshot, bool) {
	for _, m := range slices.Sorted(maps.Keys(d.snaps)) {
		if s := d.snaps[m]; s != nil && !s.Closed && failureHeldOrigin(s, d.Step.AppSlug).Evidence == origin {
			return s, true
		}
	}
	return nil, false
}

// evidenceFile files f, with no parent (NewChild.NoParent), unless found,
// as evidenceFind found it, then writes its first move to ready keyed by
// key, as failureFile does (firstMove), and returns its number.
func (d *Daemon) evidenceFile(ctx context.Context, f daemonIssue, found *github.Snapshot, key state.Key, what string) (int, error) {
	a := d.Step.Applier
	var child *github.Snapshot // the issue filed in this pass, as the create answered
	var n int
	if found != nil {
		n = found.Number
	} else {
		c, err := daemonChild(f, a.IssueTypes)
		if err != nil {
			return 0, fmt.Errorf("file %s: %w", what, err)
		}
		c.NoParent = true
		is, err := a.Client.CreateChild(ctx, a.Owner, a.Repo, c)
		if err != nil {
			return 0, fmt.Errorf("file %s: %w", what, err)
		}
		n, child = is.GetNumber(), childCreated(is, 0)
		logr.Infof("%s/%s: filed #%d, %s", a.Owner, a.Repo, n, what)
	}
	d.reread(n, false)
	if err := d.Step.firstMove(ctx, n, n, what, state.Ready, key, "Filed by self-evidence (SPEC.md, section 16).", child); err != nil {
		return 0, fmt.Errorf("file %s: %w", what, err)
	}
	return n, nil
}

// evidenceBugs files the bug of each of records that refutes a relied-on
// item (SPEC §16): type:bug, priority:p1, at ready, with the origin
// evidence=<key>, found by it first, its first move keyed event=e<key>.
// It returns records with their Bug set, but for one whose filing failed,
// which is logged and left out, so it stays pending for the next pass.
func (d *Daemon) evidenceBugs(ctx context.Context, records []evidence.Record) []evidence.Record {
	a := d.Step.Applier
	var out []evidence.Record
	for _, r := range records {
		if item, _ := evidence.Lookup(r.Key); r.Result == evidence.Refuted && item.Relied {
			found, _ := d.evidenceFind(string(r.Key))
			f := daemonIssue{Title: "Reconcile the daemon with the refuted observation " + string(r.Key), Body: renderEvidenceBug(item, r, evidenceSentence(d.evidenceSpec.text, r.Key)),
				Origin: map[string]string{"evidence": string(r.Key)}, Type: "bug", Priority: 1, Stage: state.Ready}
			bug, err := d.evidenceFile(ctx, f, found, state.Key{Field: "event", ID: "e" + string(r.Key)}, "the bug for the refuted observation "+string(r.Key))
			if err != nil {
				logr.Errorf("%s/%s: the evidence record of %s stays to write: %v", a.Owner, a.Repo, r.Key, err)
				continue
			}
			r.Bug = bug
		}
		out = append(out, r)
	}
	return out
}

// evidenceSpecTask files the spec task (SPEC §16), once a pass, when the
// evidence comments' records (evidenceRecords) have keys main's SPEC.md
// doesn't show by "Observation `<key>`: checked live" and no open issue
// has the origin evidence=spec: type:task, scope:docs, at ready, with the
// origin evidence=spec keys=<key>,<key>, its first move keyed
// event=espec<key>.
// A key section 16 has no sentence for is logged once, and left out. An
// open one found with no first move yet, as after a crash, gets it.
func (d *Daemon) evidenceSpecTask(ctx context.Context) {
	a, text := d.Step.Applier, d.evidenceSpec.text
	if d.Step.Evidence == nil || !d.evidenceSpec.has {
		return
	}
	if found, ok := d.evidenceFind("spec"); ok {
		if o := failureHeldOrigin(found, a.AppSlug); !childMoved(found, a.AppSlug, failureEdited(found, a.AppSlug)) {
			first, _, _ := strings.Cut(o.Keys, ",")
			if _, err := d.evidenceFile(ctx, daemonIssue{}, found, state.Key{Field: "event", ID: "espec" + first}, "the spec task"); err != nil {
				logr.Errorf("%s/%s: %v", a.Owner, a.Repo, err)
			}
		}
		return
	}
	var due []evidence.Record
	for _, r := range d.evidenceRecords() {
		obs := "Observation `" + string(r.Key) + "`"
		switch {
		case strings.Contains(text, obs+": checked live"):
		case !strings.Contains(text, obs):
			if !d.evidenceAbsent[r.Key] {
				logr.Warnf("%s/%s: main's SPEC.md has no sentence for the recorded observation %s, so the spec task leaves it out", a.Owner, a.Repo, r.Key)
				if d.evidenceAbsent == nil {
					d.evidenceAbsent = map[evidence.Key]bool{}
				}
				d.evidenceAbsent[r.Key] = true
			}
		default:
			due = append(due, r)
		}
	}
	if len(due) == 0 {
		return
	}
	keys := make([]string, len(due))
	for i, r := range due {
		keys[i] = string(r.Key)
	}
	f := daemonIssue{Title: evidenceSpecTitle, Body: renderEvidenceSpec(due), Type: "task", Priority: 2, Stage: state.Ready, Labels: []string{"scope:docs"},
		Origin: map[string]string{"evidence": "spec", "keys": strings.Join(keys, ",")}}
	if _, err := d.evidenceFile(ctx, f, nil, state.Key{Field: "event", ID: "espec" + keys[0]}, "the spec task"); err != nil {
		logr.Errorf("%s/%s: %v", a.Owner, a.Repo, err)
	}
}
