package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/repo"
)

// Self-evidence's records (SPEC §16, §9.4's "Evidence comments") are the
// App's evidence comments on the digest: one per pass that has records to
// write, read back after each poll, so a key recorded before a restart
// isn't recorded again. Only a repo whose main has a SPEC.md with a
// section 16 gets them: on any other, the records are only logged.

// digestEvidence is an evidence comment of the App's: the issue it's on,
// when it was created, the keys it records as confirmed and as refuted,
// the bug each refutation filed, and whether it was edited, which makes it
// count for nothing (SPEC §9.4).
type digestEvidence struct {
	issue              int
	at                 time.Time
	confirmed, refuted []evidence.Key
	bugs               map[evidence.Key]int
	edited             bool
}

// evidenceRead reads m, the evidence marker of a comment on issue n,
// created at, edited or not. A key that doesn't decode, and a bug that
// names no number, are left out.
func evidenceRead(n int, m github.Marker, edited bool, at time.Time) digestEvidence {
	e := digestEvidence{issue: n, at: at, edited: edited, bugs: map[evidence.Key]int{},
		confirmed: evidenceKeys(m.Fields["confirmed"]), refuted: evidenceKeys(m.Fields["refuted"])}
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
// comments on issue n hold, the oldest comment's first, so a key two of
// them name is the older's. A record's time is its comment's, and its
// summary is empty: the comment's text is for people, and only its marker
// is read.
func (g *digestState) evidenceKnown(n int) []evidence.Record {
	ids := slices.SortedFunc(maps.Keys(g.evidence), func(a, b int64) int {
		return cmp.Or(g.evidence[a].at.Compare(g.evidence[b].at), cmp.Compare(a, b))
	})
	seen := map[evidence.Key]bool{}
	var out []evidence.Record
	for _, id := range ids {
		c := g.evidence[id]
		if c.issue != n || c.edited {
			continue
		}
		add := func(keys []evidence.Key, result evidence.Result) {
			for _, k := range keys {
				if !seen[k] {
					seen[k] = true
					out = append(out, evidence.Record{Key: k, Result: result, At: c.at, Bug: c.bugs[k]})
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
// it reads nothing.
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
	d.evidenceSpec.read, d.evidenceSpec.has = true, has
}

// evidenceLoad loads into the recorder, after a poll, the records the
// App's never-edited evidence comments on the digest hold, on a repo
// self-evidence runs on, once a digest is found. So a key recorded before
// a restart isn't recorded again, and one whose comment was edited counts
// for nothing, and is recorded again at its next observation. Records
// still to write stay, but for one a comment records already, as after a
// post whose answer was lost (evidence's Recorder.Load). After the start's
// first poll it logs the recorder's status, once.
func (d *Daemon) evidenceLoad() {
	rec, g := d.Step.Evidence, &d.digest
	if rec == nil {
		return
	}
	if nums := slices.Sorted(maps.Keys(g.issues)); len(nums) > 0 && d.evidenceSpec.has {
		rec.Load(g.evidenceKnown(nums[0]))
	}
	if !d.evidenceStarted {
		d.evidenceStarted = true
		rec.LogStatus(fmt.Sprintf("%s/%s: ", d.Step.Owner, d.Step.Repo))
	}
}

// evidencePost writes the recorder's pending records on digest n, which
// is on: in one comment (evidenceRender), recorded at once, as the poll
// would, so a replay in the same pass posts nothing again, then marked
// written, and the recorder's status logged. A post that fails is logged,
// and its records stay pending for the next pass. On a repo whose main has
// no SPEC.md with a section 16, each is logged and marked written, and
// nothing is posted; before main's SPEC.md is first read, nothing is done.
func (d *Daemon) evidencePost(ctx context.Context, n int) {
	a, g, rec := d.Step.Applier, &d.digest, d.Step.Evidence
	if rec == nil || !d.evidenceSpec.read {
		return
	}
	pending := rec.Pending()
	if len(pending) == 0 {
		return
	}
	if !d.evidenceSpec.has {
		for _, r := range pending {
			logr.Infof("%s/%s: evidence: %s %s, not posted, as main's SPEC.md has no section 16: %s", a.Owner, a.Repo, r.Key, r.Result, r.Summary)
		}
		rec.Written(evidenceKeysOf(pending))
		return
	}
	var notify []string
	if d.Config != nil {
		notify = d.Config.Notify
	}
	text, k, err := evidenceRender(pending, notify)
	if err != nil {
		logr.Errorf("the evidence records on %s/%s#%d, the digest, can't be written, so they stay to write: %v", a.Owner, a.Repo, n, err)
		return
	}
	c, resp, err := a.Client.Issues.CreateComment(ctx, a.Owner, a.Repo, n, gogithub.IssueCommentRequest{Body: text})
	if moved := digestMoved(a, resp, nil); moved != nil {
		err = moved // a redirected POST posted nothing, as for digestAnnounce
	}
	if err != nil {
		logr.Errorf("posting %s on %s/%s#%d, the digest, failed, so they're posted on a later pass: %v", waitCount(k, "evidence record"), a.Owner, a.Repo, n, err)
		return
	}
	g.record(c.GetID(), n, github.ParseMarkers(text), false, c.GetCreatedAt().Time)
	g.wrote = latest(g.wrote, c.GetCreatedAt().Time)
	rec.Written(evidenceKeysOf(pending[:k]))
	logr.Infof("wrote %s on %s/%s#%d, the digest, in comment %d", waitCount(k, "evidence record"), a.Owner, a.Repo, n, c.GetID())
	rec.LogStatus(fmt.Sprintf("%s/%s: ", a.Owner, a.Repo))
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
