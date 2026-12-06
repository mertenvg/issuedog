package github_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/logr/v2"
)

// observeReport is one report to an observeLog.
type observeReport struct {
	Key       evidence.Key
	Confirmed bool
	Summary   string
}

// observeLog is an evidence.Observer that keeps every report, in order.
type observeLog struct {
	mu  sync.Mutex
	all []observeReport
}

func (o *observeLog) Observe(key evidence.Key, confirmed bool, summary string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.all = append(o.all, observeReport{key, confirmed, summary})
}

// of returns the reports on key.
func (o *observeLog) of(key evidence.Key) []observeReport {
	o.mu.Lock()
	defer o.mu.Unlock()
	var got []observeReport
	for _, r := range o.all {
		if r.Key == key {
			got = append(got, r)
		}
	}
	return got
}

// want asserts that key's reports are each confirmed, or each refuted,
// with each summary on one line holding every part, and that there's at
// least one.
func (o *observeLog) want(t *testing.T, key evidence.Key, confirmed bool, parts ...string) {
	t.Helper()
	got := o.of(key)
	if len(got) == 0 {
		t.Errorf("%s: no report; want one, confirmed %t", key, confirmed)
	}
	for _, r := range got {
		if r.Confirmed != confirmed || strings.Contains(r.Summary, "\n") {
			t.Errorf("%s: %+v; want confirmed %t on one line", key, r, confirmed)
		}
		for _, p := range parts {
			if !strings.Contains(r.Summary, p) {
				t.Errorf("%s: summary %q; want it to name %q", key, r.Summary, p)
			}
		}
	}
}

// none asserts that key has no report.
func (o *observeLog) none(t *testing.T, key evidence.Key) {
	t.Helper()
	if got := o.of(key); len(got) != 0 {
		t.Errorf("%s: %+v; want no report", key, got)
	}
}

// observedClient is a client of f whose answers rewrite may change, as
// rateMeterClient's, with an observeLog as its Observer.
func observedClient(t *testing.T, f *githubtest.Fake, rewrite func(*http.Response)) (*github.Client, *observeLog) {
	t.Helper()
	if rewrite == nil {
		rewrite = func(*http.Response) {}
	}
	c := rateMeterClient(t, f, rewrite)
	log := &observeLog{}
	c.Observer = log
	return c, log
}

// observeSpend makes one request of f below any client, so it costs its
// resource a request no client's meter counts, as another client's would.
func observeSpend(t *testing.T, f *githubtest.Fake, path string) {
	req, err := http.NewRequest(http.MethodGet, f.URL()+path, nil)
	if err != nil {
		t.Error(err)
		return
	}
	req.Header.Set("Authorization", "token fake-token")
	resp, err := f.Transport().RoundTrip(req)
	if err != nil {
		t.Error(err)
		return
	}
	_ = resp.Body.Close()
}

// rewriteBody replaces the JSON body of resp with edit's change to it.
func rewriteBody(t *testing.T, resp *http.Response, edit func(any) any) {
	var v any
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Error(err)
		return
	}
	_ = resp.Body.Close()
	data, err := json.Marshal(edit(v))
	if err != nil {
		t.Error(err)
		return
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
}

// A pass of only 304s on core, ending with core's remaining as the pass
// before left it, with the same reset, confirms that 304s are free; one
// ending lower refutes it. A pass with a counted request, or with no pass
// before, judges nothing. Taking the cost makes no request.
func TestObserveConditional304Free(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, lower := range []bool{false, true} {
		f := githubtest.New(t, "o/r", "issuedog")
		n := f.AddIssue("owner", "Title", "body")
		c, log := observedClient(t, f, nil)
		read := func() {
			t.Helper()
			if _, _, err := c.Issues.Get(ctx, "o", "r", n); err != nil {
				t.Fatal(err)
			}
		}
		read()
		c.Meter.Take() // no pass before
		read()         // a 304
		read()         // another
		other := f.AddIssue("owner", "Other", "body")
		if _, _, err := c.Issues.Get(ctx, "o", "r", other); err != nil {
			t.Fatal(err)
		}
		c.Meter.Take() // a counted request
		log.none(t, "conditional-304-free")
		if lower {
			f.BeforeRequest(func(r githubtest.Request) bool { return r.Path == "/issues/"+strconv.Itoa(n) }, func() {
				observeSpend(t, f, "/repos/o/r/issues/99")
			})
		}
		read()
		read()
		requests := len(f.Requests())
		c.Meter.Take()
		if got := len(f.Requests()); got != requests {
			t.Errorf("Take made %d requests; want none", got-requests)
		}
		if lower {
			log.want(t, "conditional-304-free", false, "core remaining 4997", "2 304s", "4998 the pass before")
		} else {
			log.want(t, "conditional-304-free", true, "core remaining 4998", "2 304s", "4998 the pass before")
		}
		log.none(t, "search-304-free")
	}
}

// The same for the search resource, under its own key.
func TestObserveSearch304Free(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, lower := range []bool{false, true} {
		f := githubtest.New(t, "o/r", "issuedog")
		c, log := observedClient(t, f, nil)
		search := func() {
			t.Helper()
			if _, err := c.ReadyBlocked(ctx, "o", "r"); err != nil {
				t.Fatal(err)
			}
		}
		search()
		c.Meter.Take()
		if lower {
			f.BeforeRequest(func(r githubtest.Request) bool { return r.Path == "/search/issues" }, func() {
				observeSpend(t, f, "/search/issues?q=other")
			})
		}
		search() // a 304
		c.Meter.Take()
		if lower {
			log.want(t, "search-304-free", false, "search remaining 28", "1 304", "29 the pass before")
		} else {
			log.want(t, "search-304-free", true, "search remaining 29", "1 304", "29 the pass before")
		}
		log.none(t, "conditional-304-free")
	}
}

// observeReadyIssues files two ready tasks in f, each blocked by an open
// issue, and returns their numbers, oldest first.
func observeReadyIssues(f *githubtest.Fake) (int, int) {
	a := f.AddIssue("owner", "A", "body", "stage:ready")
	b := f.AddIssue("owner", "B", "body", "stage:ready")
	f.SetBlockedBy(a, f.AddIssue("owner", "Blocker of A", "body"))
	f.SetBlockedBy(b, f.AddIssue("owner", "Blocker of B", "body"))
	return a, b
}

// The blocked search answering 200 confirms it accepts advanced_search, and
// a page of two hits oldest first confirms its order; a hit whose blockers
// read shows an open blocker confirms the search finds it, and a blocked_by
// listing whose entries have their state confirms that.
func TestObserveSearchBlocked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	a, b := observeReadyIssues(f)
	c, log := observedClient(t, f, nil)
	if _, err := c.Blockers(ctx, "o", "r", a); err != nil {
		t.Fatal(err)
	}
	log.none(t, "search-blocked-finds") // before the search, no hit
	got, err := c.ReadyBlocked(ctx, "o", "r")
	if err != nil || !got[a] || !got[b] {
		t.Fatalf("ReadyBlocked = %v, %v; want #%d and #%d", got, err, a, b)
	}
	log.want(t, "search-blocked-accepts", true, "200")
	log.want(t, "search-blocked-order", true, "2 hits")
	if _, err := c.Blockers(ctx, "o", "r", a); err != nil {
		t.Fatal(err)
	}
	log.want(t, "search-blocked-finds", true, "#"+strconv.Itoa(a), "1 open of 1")
	log.want(t, "blocked-by-state", true, "each of 1")
}

// A page out of created order refutes the search's order, and a 422
// refutes that it accepts the query.
func TestObserveSearchBlockedRefuted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	a, b := observeReadyIssues(f)
	c, log := observedClient(t, f, func(resp *http.Response) {
		if resp.Request.URL.Path != "/search/issues" || resp.StatusCode != http.StatusOK {
			return
		}
		rewriteBody(t, resp, func(v any) any {
			m := v.(map[string]any)
			items := m["items"].([]any)
			slices.Reverse(items)
			return m
		})
	})
	if _, err := c.ReadyBlocked(ctx, "o", "r"); err != nil {
		t.Fatal(err)
	}
	log.want(t, "search-blocked-order", false, "#"+strconv.Itoa(a), "after #"+strconv.Itoa(b), "a page of 2")

	f2 := githubtest.New(t, "o/r", "issuedog")
	c2, log2 := observedClient(t, f2, nil)
	checksAnswerOnce(f2, "/search/issues", http.StatusUnprocessableEntity)
	if _, err := c2.ReadyBlocked(ctx, "o", "r"); err == nil {
		t.Fatal("ReadyBlocked answered 422: no error")
	}
	log2.want(t, "search-blocked-accepts", false, "422")
	log2.none(t, "search-blocked-order")
}

// A blocked_by listing with an entry that lacks its state refutes that
// GitHub gives it. An open blocker of an issue the search didn't find
// observes nothing of the search.
func TestObserveBlockedByState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	a, _ := observeReadyIssues(f)
	f.SetBlockedBy(a, f.AddIssue("owner", "Another blocker", "body"))
	c, log := observedClient(t, f, func(resp *http.Response) {
		if !strings.HasSuffix(resp.Request.URL.Path, "/dependencies/blocked_by") {
			return
		}
		rewriteBody(t, resp, func(v any) any {
			delete(v.([]any)[1].(map[string]any), "state")
			return v
		})
	})
	if _, err := c.Blockers(ctx, "o", "r", a); err != nil {
		t.Fatal(err)
	}
	log.want(t, "blocked-by-state", false, "1 of 2")
	log.none(t, "search-blocked-finds")
}

// A 200 from the search, an issue's own reactions, and its blocked_by and
// blocking listings is reported under each one's key: confirmed with an
// ETag, refuted with none. A comment's reactions are none of them.
func TestObserveETags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, strip := range []bool{false, true} {
		f := githubtest.New(t, "o/r", "issuedog")
		a, _ := observeReadyIssues(f)
		f.AddIssueReaction(a, "owner", "+1")
		comment := f.AddComment(a, "owner", "hi")
		f.AddReaction(comment, "owner", "+1")
		c, log := observedClient(t, f, func(resp *http.Response) {
			if strip {
				resp.Header.Del("ETag")
			}
		})
		if _, err := c.ReadyBlocked(ctx, "o", "r"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.IssueReactions(ctx, "o", "r", a); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Reactions(ctx, "o", "r", comment); err != nil {
			t.Fatal(err)
		}
		if _, err := c.BlockedBy(ctx, "o", "r", a); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Blocking(ctx, "o", "r", a); err != nil {
			t.Fatal(err)
		}
		carried := map[bool]string{false: "carried an ETag", true: "carried no ETag"}[strip]
		log.want(t, "search-etag", !strip, "a 200 from the issue search "+carried)
		log.want(t, "reactions-etag", !strip, "a 200 from an issue's reactions "+carried)
		log.want(t, "blocked-by-etag", !strip, "a 200 from a blocked_by listing "+carried)
		log.want(t, "blocking-etag", !strip, "a 200 from a blocking listing "+carried)
		if n := len(log.of("reactions-etag")); n != 1 {
			t.Errorf("reactions-etag reported %d times; want once, for the issue's own", n)
		}
	}
}

// The startup check's branch-rules read observes whether it answers 200
// with every rule it needs: all of them confirm it, one missing or a 404
// refutes it. Another branch's read observes nothing.
func TestObserveRulesBranchesAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	need := []string{"creation", "deletion", "non_fast_forward"}
	for _, tc := range []struct {
		name      string
		rules     []string
		status    int
		confirmed bool
		part      string
	}{
		{"all", need, 0, true, "200 with creation, deletion, non_fast_forward"},
		{"one missing", []string{"creation", "non_fast_forward"}, 0, false, "200 without deletion"},
		{"a 404", need, http.StatusNotFound, false, "404"},
	} {
		f := githubtest.New(t, "o/r", "issuedog")
		f.SetRulesets(githubtest.Ruleset{Pattern: "issuedog/*", Rules: tc.rules})
		c, log := observedClient(t, f, nil)
		if _, err := c.BranchRuleTypes(ctx, "o", "r", "issuedog/7-x", nil); err != nil {
			t.Fatal(err)
		}
		log.none(t, "rules-branches-answers")
		if tc.status != 0 {
			checksAnswerOnce(f, "/rules/branches/issuedog/ruleset-check", tc.status)
		}
		if _, err := c.BranchRuleTypes(ctx, "o", "r", "issuedog/ruleset-check", need); err != nil {
			t.Fatal(err)
		}
		t.Run(tc.name, func(t *testing.T) { log.want(t, "rules-branches-answers", tc.confirmed, tc.part) })
	}
}

// The org issue-types read for a personal account observes whether it
// answers 404; for an account the caller doesn't say is one, it observes
// nothing.
func TestObserveIssueTypesPersonal404(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	c, log := observedClient(t, f, nil)
	if _, _, err := c.OrgIssueTypes(ctx, "o", false); err != nil {
		t.Fatal(err)
	}
	log.none(t, "issue-types-personal-404")
	if _, _, err := c.OrgIssueTypes(ctx, "o", true); err != nil {
		t.Fatal(err)
	}
	log.want(t, "issue-types-personal-404", false, "answered 200")

	f2 := githubtest.New(t, "o/r", "issuedog")
	f2.SetPersonalAccount()
	c2, log2 := observedClient(t, f2, nil)
	if _, isOrg, err := c2.OrgIssueTypes(ctx, "o", true); err != nil || isOrg {
		t.Fatalf("OrgIssueTypes of a personal account = %t, %v; want no org", isOrg, err)
	}
	log2.want(t, "issue-types-personal-404", true, "answered 404")
}

// Removing a link the listing showed confirms it, as 204 or the fake's
// 200; removing one that's gone, a 404, refutes it.
func TestObserveBlockedByDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	a, _ := observeReadyIssues(f)
	c, log := observedClient(t, f, nil)
	blockers, err := c.BlockedBy(ctx, "o", "r", a)
	if err != nil || len(blockers) != 1 {
		t.Fatalf("BlockedBy = %v, %v; want one", blockers, err)
	}
	id := blockers[0].GetID()
	checksAnswerOnce(f, "/issues/"+strconv.Itoa(a)+"/dependencies/blocked_by/"+strconv.FormatInt(id, 10), http.StatusNoContent)
	if err := c.RemoveBlockedBy(ctx, "o", "r", a, id); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveBlockedBy(ctx, "o", "r", a, id); err != nil {
		t.Fatal(err)
	}
	if got := log.of("blocked-by-delete"); len(got) != 2 || !strings.Contains(got[0].Summary, "answered 204") || !strings.Contains(got[1].Summary, "answered 200") {
		t.Errorf("blocked-by-delete: %+v; want a 204, then a 200", got)
	}
	log.want(t, "blocked-by-delete", true)
	log2 := &observeLog{}
	c.Observer = log2
	if err := c.RemoveBlockedBy(ctx, "o", "r", a, id); err == nil {
		t.Fatal("RemoveBlockedBy of a link that's gone: no error")
	}
	log2.want(t, "blocked-by-delete", false, "answered 404")
}

// The comments query's answer gives the owner's type, so after an issue's
// snapshot, PersonalOwner says a personal account is one, with no request
// of its own, and the org issue-types read it's passed to observes its 404.
// An org is no personal account, and before any snapshot neither is known.
func TestPersonalOwnerFromSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, personal := range []bool{true, false} {
		f := githubtest.New(t, "o/r", "issuedog")
		if personal {
			f.SetPersonalAccount()
		}
		n := f.AddIssue("owner", "A", "body")
		c, log := observedClient(t, f, nil)
		if c.PersonalOwner("o") {
			t.Errorf("personal %t: PersonalOwner before a snapshot = true; want false", personal)
		}
		if _, err := c.Snapshot(ctx, "o", "r", n); err != nil {
			t.Fatal(err)
		}
		requests := len(f.Requests())
		if got := c.PersonalOwner("O"); got != personal {
			t.Errorf("PersonalOwner after a snapshot = %t; want %t", got, personal)
		}
		if got := len(f.Requests()); got != requests {
			t.Errorf("personal %t: PersonalOwner made %d requests; want none", personal, got-requests)
		}
		if _, _, err := c.OrgIssueTypes(ctx, "o", c.PersonalOwner("o")); err != nil {
			t.Fatal(err)
		}
		if personal {
			log.want(t, "issue-types-personal-404", true, "answered 404")
		} else {
			log.none(t, "issue-types-personal-404")
		}
	}
}

// The search's answer is the caller's to change: an issue the caller adds
// to it, as the pick adds one it finds blocked, is no hit, so its blockers
// observe nothing of the search.
func TestObserveSearchHitsOwnCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	a, _ := observeReadyIssues(f)
	f.FreezeSearch()
	lagging := f.AddIssue("owner", "C", "body", "stage:ready")
	f.SetBlockedBy(lagging, f.AddIssue("owner", "Blocker of C", "body"))
	c, log := observedClient(t, f, nil)
	got, err := c.ReadyBlocked(ctx, "o", "r")
	if err != nil || !got[a] || got[lagging] {
		t.Fatalf("ReadyBlocked = %v, %v; want #%d and not #%d", got, err, a, lagging)
	}
	got[lagging] = true
	if _, err := c.Blockers(ctx, "o", "r", lagging); err != nil {
		t.Fatal(err)
	}
	log.none(t, "search-blocked-finds")
}

// A read on every pass observes on every answer, but once its key has a
// record, the client tells the recorder nothing more, so it logs no warning
// of a key recorded already: not for the search's pages, an issue's
// reactions, its blocked_by and blocking listings, or a search hit's
// blockers, nor for a key loaded from an earlier run's records, nor for a
// new subject of a recorded key.
func TestObserveRecordedOnce(t *testing.T) {
	ctx := context.Background()
	f := githubtest.New(t, "o/r", "issuedog")
	a, _ := observeReadyIssues(f)
	f.AddIssueReaction(a, "owner", "+1")
	c := rateMeterClient(t, f, func(*http.Response) {})
	rec := &evidence.Recorder{}
	rec.Load([]evidence.Record{{Key: "blocking-etag", Result: evidence.Confirmed}})
	c.Observer = rec
	stop := logtest.Capture(t, logr.All)
	for range 3 {
		if _, err := c.ReadyBlocked(ctx, "o", "r"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.IssueReactions(ctx, "o", "r", a); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Blockers(ctx, "o", "r", a); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Blocking(ctx, "o", "r", a); err != nil {
			t.Fatal(err)
		}
	}
	c.Observe("closed-event-node-id", "CE_1", true, "seen")
	c.Observe("closed-event-node-id", "CE_2", false, "seen")
	logs := stop()
	if strings.Contains(logs, "recorded") && strings.Contains(logs, "already") {
		t.Errorf("logs = %q; want no warning of a key recorded already", logs)
	}
	for _, key := range []evidence.Key{"search-etag", "search-blocked-accepts", "search-blocked-order", "reactions-etag",
		"blocked-by-etag", "blocked-by-state", "search-blocked-finds", "blocking-etag", "closed-event-node-id"} {
		if !rec.Recorded(key) {
			t.Errorf("%s has no record; want one", key)
		}
	}
	for _, r := range rec.Records() {
		if r.Key == "closed-event-node-id" && r.Result != evidence.Confirmed {
			t.Errorf("closed-event-node-id recorded %s; want its first observation, confirmed", r.Result)
		}
	}
}

// An Observer that can't say which keys it has a record of is told of
// each subject, as before.
func TestObserveUnrecordedObserver(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	c, log := observedClient(t, f, nil)
	c.Observe("closed-event-node-id", "CE_1", true, "seen")
	c.Observe("closed-event-node-id", "CE_2", true, "seen")
	if n := len(log.of("closed-event-node-id")); n != 2 {
		t.Errorf("closed-event-node-id reported %d times; want twice, once a subject", n)
	}
}
