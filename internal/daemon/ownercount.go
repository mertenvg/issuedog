package daemon

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
)

// This file caches each issue's owner counts (ownerneed.go) after its last
// good step 1, for the digest's section on how often each open story
// needed the owner (SPEC §9.4, "Counting the owner's interventions"). It
// reads only snapshots the daemon holds and the digest's body as listed,
// so it costs no request.

// ownerEntry is an issue's owner counts as of its last good step 1, with
// its parent in this repo, or 0 for none, and whether it's a story
// (storyIssue).
type ownerEntry struct {
	Parent int
	Story  bool
	Counts ownerCount
}

// ownerStory is an open story's line in the digest: its number, its raw
// title, and its own counts and its children's, summed by reason.
type ownerStory struct {
	Issue  int
	Title  string
	Counts ownerCount
}

// ownerAbove are the reasons above target, in the order a story's line
// names them.
var ownerAbove = []ownerReason{ownerHandoff, ownerHold, ownerOverrule, ownerStateError, ownerOther}

// ownerCountSet caches the owner counts of s, which step 1 just succeeded
// on, with its dirty content dirt (Daemon.ownerCounts). An epic whose plan
// data can't be read is logged and counted as no story.
func (d *Daemon) ownerCountSet(s *github.Snapshot, dirt Dirt) {
	st := d.Step
	story, err := storyIssue(s, st.AppSlug, dirt.Has)
	if err != nil {
		logr.Errorf("%s/%s#%d is counted as no story on the digest: %v", st.Owner, st.Repo, s.Number, err)
		story = false
	}
	e := ownerEntry{Story: story, Counts: ownerCountOf(ownerNeedsOf(s, st.AppSlug, dirt.Has))}
	if s.ParentRepo == "" {
		e.Parent = s.Parent
	}
	if d.ownerCounts == nil {
		d.ownerCounts = map[int]ownerEntry{}
	}
	d.ownerCounts[s.Number] = e
	delete(d.ownerKept.unknown, s.Number)
}

// ownerCountLeave drops issue n's counts as it leaves the pipeline, unless
// a story's line may still sum them: its own, as a story, or its parent's
// in this repo. So a closed child's counts stay in its story's total.
func (d *Daemon) ownerCountLeave(n int) {
	delete(d.ownerKept.unknown, n)
	if e, ok := d.ownerCounts[n]; ok && !e.Story && e.Parent == 0 {
		delete(d.ownerCounts, n)
	}
}

// ownerSum is story n's own counts and those of every issue whose parent
// it is, summed by reason.
func (d *Daemon) ownerSum(n int) ownerCount {
	c := ownerCount{}
	for _, e := range d.ownerCounts {
		if e.Parent == n {
			for r, k := range e.Counts {
				c[r] += k
			}
		}
	}
	for r, k := range d.ownerCounts[n].Counts {
		c[r] += k
	}
	return c
}

// ownerStories are the open stories the daemon holds a snapshot of, by
// issue number, each with its counts summed (ownerSum), plus what a start
// read back for it (ownerKeptState).
func (d *Daemon) ownerStories() []ownerStory {
	var stories []ownerStory
	for _, n := range slices.Sorted(maps.Keys(d.ownerCounts)) {
		s := d.snaps[n]
		if !d.ownerCounts[n].Story || s == nil || s.Closed {
			continue
		}
		c := d.ownerSum(n)
		for r, k := range d.ownerKept.offset[n] {
			c[r] += k
		}
		for r, k := range d.ownerKept.counts[n] {
			c[r] = max(c[r], k)
		}
		stories = append(stories, ownerStory{Issue: n, Title: s.Title, Counts: c})
	}
	return stories
}

// ownerKeptState is what a start read back of the stories' counts from the
// digest's body. A child that closed before the start has no snapshot, so
// its counts went with the last daemon, though its story's total, as the
// body showed it, still holds them. So the start reads each story's total
// back (ownerKeptRead), and a story's line shows no less than it while
// any issue the start's first poll listed open has had no good step 1
// since (unknown). Once none has, what each total held over the counts
// of the issues known then, those of the children closed before the
// start, is kept as the story's offset (ownerKeptSettle), added from then
// on. So a restart leaves each total as it was, and writes no body for it.
type ownerKeptState struct {
	counts  map[int]ownerCount // each story's total as the body showed it, till settled
	offset  map[int]ownerCount // what each total held over the issues known, once settled
	unknown map[int]bool       // the issues the start's first poll listed open, till their step 1 succeeds or they leave
}

// ownerCountList records open issue n, which the poll listed, as one whose
// counts aren't known yet, if the poll is the start's first, start.
func (d *Daemon) ownerCountList(n int, start bool) {
	if !start {
		return
	}
	if d.ownerKept.unknown == nil {
		d.ownerKept.unknown = map[int]bool{}
	}
	d.ownerKept.unknown[n] = true
}

// ownerKeptStoryRE is a story's line as digestRenderStories writes it. Its
// title, escaped, is one line, and what follows the last " — direction
// rounds" is the App's.
var ownerKeptStoryRE = regexp.MustCompile(`^- #([1-9][0-9]{0,8})(?:: .*)? — direction rounds ([0-9]{1,9}), go-ahead ([0-9]{1,9}), PR review ([0-9]{1,9}); (?:on target|above target: (.+))$`)

// ownerKeptRead reads each story's total back from body, the digest's body
// as the App wrote it (digestKeptRead): the lines under the section's
// heading, each in the form digestRenderStories writes it. Anything else
// is passed over.
func (d *Daemon) ownerKeptRead(body string) {
	d.ownerKept.counts = nil
	parts := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n")
	i := slices.Index(parts, digestRenderStoriesHeading)
	if i < 0 || i+1 >= len(parts) {
		return
	}
	for _, line := range strings.Split(parts[i+1], "\n") {
		n, c, ok := ownerKeptLine(line)
		if !ok {
			continue
		}
		if d.ownerKept.counts == nil {
			d.ownerKept.counts = map[int]ownerCount{}
		}
		d.ownerKept.counts[n] = c
	}
}

// ownerKeptLine reads a story's number and counts back from its line, or
// reports that it isn't one.
func ownerKeptLine(line string) (int, ownerCount, bool) {
	m := ownerKeptStoryRE.FindStringSubmatch(line)
	if m == nil {
		return 0, nil, false
	}
	n, _ := strconv.Atoi(m[1]) // at most 9 digits
	c := ownerCount{}
	for j, r := range []ownerReason{ownerDirection, ownerGoAhead, ownerPRReview} {
		c[r], _ = strconv.Atoi(m[2+j])
	}
	if m[5] != "" {
		for _, f := range strings.Split(m[5], ", ") {
			i := strings.LastIndexByte(f, ' ')
			if i < 0 {
				return 0, nil, false
			}
			k, err := strconv.Atoi(f[i+1:])
			r := slices.IndexFunc(ownerAbove, func(r ownerReason) bool { return digestRenderReasonName(r) == f[:i] })
			if err != nil || k <= 0 || r < 0 {
				return 0, nil, false
			}
			c[ownerAbove[r]] = k
		}
	}
	return n, c, true
}

// ownerKeptSettle turns the totals read back into offsets (ownerKeptState)
// once every issue the start's first poll listed open has had a good step
// 1 or left: each story's offset is what its total held, by reason, over
// its counts known now (ownerSum).
func (d *Daemon) ownerKeptSettle() {
	o := &d.ownerKept
	if o.counts == nil || len(o.unknown) > 0 {
		return
	}
	for n, kept := range o.counts {
		c, off := d.ownerSum(n), ownerCount{}
		for r, k := range kept {
			if k > c[r] {
				off[r] = k - c[r]
			}
		}
		if o.offset == nil {
			o.offset = map[int]ownerCount{}
		}
		o.offset[n] = off
	}
	o.counts = nil
}

// The owner-counts marker keeps every cached entry in the digest's body,
// on the line before its identity marker (digestRenderBody), so a start
// reads them back with no request (digestKeptRead): a closed child's, which
// no step 1 caches again, included (SPEC §5, §9.4).
const (
	ownerCountsKind    = "owner-counts"
	ownerCountsVersion = "1"
)

// ownerCountKeys names each reason as the owner-counts marker's JSON keys
// it, by ownerReason.
var ownerCountKeys = [...]string{
	ownerDirection:  "round",
	ownerGoAhead:    "go-ahead",
	ownerPRReview:   "pr-review",
	ownerHandoff:    "hand-off",
	ownerHold:       "hold",
	ownerOverrule:   "overrule",
	ownerStateError: "state-error",
	ownerOther:      "other",
}

// ownerCountsJSON is an entry as the owner-counts marker's data holds it:
// its issue, its parent in this repo or 0, whether it's a story, and its
// counts above 0, by reason (ownerCountKeys). Each field must be there.
type ownerCountsJSON struct {
	N     *int           `json:"n"`
	Story *int           `json:"story"`
	S     *bool          `json:"s"`
	C     map[string]int `json:"c"`
}

// ownerCountsMarker is the owner-counts marker holding entries, by issue,
// in issue-number order, so the same entries are the same bytes.
func ownerCountsMarker(entries map[int]ownerEntry) (github.Marker, error) {
	list := make([]ownerCountsJSON, 0, len(entries))
	for _, n := range slices.Sorted(maps.Keys(entries)) {
		e := entries[n]
		c := map[string]int{}
		for r, k := range e.Counts {
			if k > 0 {
				c[ownerCountKeys[r]] = k
			}
		}
		list = append(list, ownerCountsJSON{N: &n, Story: &e.Parent, S: &e.Story, C: c})
	}
	data, err := markerData(list)
	if err != nil {
		return github.Marker{}, fmt.Errorf("owner counts: %w", err)
	}
	return github.Marker{Kind: ownerCountsKind, Fields: map[string]string{"v": ownerCountsVersion, "data": data}}, nil
}

// ownerCountsRead reads the entries back from body, the digest's body as
// the App wrote it (digestKeptApp), as ownerCountsMarker wrote them. With
// no owner-counts marker there are none. One that doesn't read back is an
// error: a second one, another version, or data that isn't base64url, raw
// DEFLATE, or JSON of exactly ownerCountsJSON's fields, each issue once.
func ownerCountsRead(body, appSlug string) (map[int]ownerEntry, error) {
	var found []github.Marker
	for _, m := range github.TrustedMarkers(github.Author{Login: appSlug + "[bot]", Type: "Bot"}, body, appSlug) {
		if m.Kind == ownerCountsKind {
			found = append(found, m)
		}
	}
	if len(found) == 0 {
		return nil, nil
	}
	if len(found) > 1 {
		return nil, fmt.Errorf("owner counts: %d markers, not one", len(found))
	}
	if v := found[0].Fields["v"]; v != ownerCountsVersion {
		return nil, fmt.Errorf("owner counts: version %q, not %s", v, ownerCountsVersion)
	}
	var list []ownerCountsJSON
	if err := readMarkerData(found[0].Fields["data"], &list); err != nil {
		return nil, fmt.Errorf("owner counts: %w", err)
	}
	entries := map[int]ownerEntry{}
	for _, j := range list {
		if j.N == nil || j.Story == nil || j.S == nil || j.C == nil {
			return nil, errors.New("owner counts: an entry without each of n, story, s and c")
		}
		n := *j.N
		if _, dup := entries[n]; dup || n <= 0 || *j.Story < 0 || *j.Story == n {
			return nil, fmt.Errorf("owner counts: entry for #%d, with story %d, again or out of range", n, *j.Story)
		}
		c := ownerCount{}
		for key, k := range j.C {
			r := slices.Index(ownerCountKeys[:], key)
			if r < 0 || k <= 0 {
				return nil, fmt.Errorf("owner counts: #%d counts %d of %q", n, k, key)
			}
			c[ownerReason(r)] = k
		}
		entries[n] = ownerEntry{Parent: *j.Story, Story: *j.S, Counts: c}
	}
	return entries, nil
}

// ownerCountsKeep puts each entry the digest's body held, body, as the App
// wrote it, into the cache (Daemon.ownerCounts) where none is cached yet,
// as on a start. A step 1 that succeeds on its issue replaces it
// (ownerCountSet). A marker that doesn't read back is logged, and gives
// none.
func (d *Daemon) ownerCountsKeep(body string) {
	st := d.Step
	entries, err := ownerCountsRead(body, st.AppSlug)
	if err != nil {
		logr.Errorf("%s/%s: the digest's owner counts read back as none: %v", st.Owner, st.Repo, err)
		return
	}
	for n, e := range entries {
		if _, ok := d.ownerCounts[n]; ok {
			continue
		}
		if d.ownerCounts == nil {
			d.ownerCounts = map[int]ownerEntry{}
		}
		d.ownerCounts[n] = e
	}
}
