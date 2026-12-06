package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/evidence"
)

// observations is an Observer that keeps each observation as "<key>
// confirmed" or "<key> refuted: <summary>".
type observations struct {
	mu  sync.Mutex
	got []string
}

func (o *observations) Observe(key evidence.Key, confirmed bool, summary string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if confirmed {
		o.got = append(o.got, string(key)+" confirmed")
		return
	}
	o.got = append(o.got, string(key)+" refuted: "+summary)
}

// closerRepo is the repository part of a closer query's answer.
const closerRepo = `"repository":{"nameWithOwner":"o/r","defaultBranchRef":{"name":"main"}}`

// A closer query's answer refutes what it shows wrong: a node_id that
// resolves to nothing or to another type, a null state reason, a pull
// request closer with a null field, another type of closer, and an error
// other than FORBIDDEN beside a null closer. An error under node that
// isn't NOT_FOUND observes nothing.
func TestClosingEvidenceRefuted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		answer string
		want   []string
	}{
		{`{"data":{` + closerRepo + `,"node":null},"errors":[{"type":"NOT_FOUND","path":["node"],"message":"gone"}]}`,
			[]string{"closed-event-node-id refuted: a closed event's node_id resolved to nothing"}},
		{`{"data":{` + closerRepo + `,"node":{"__typename":"ReopenedEvent"}}}`,
			[]string{`closed-event-node-id refuted: a closed event's node_id resolved to a "ReopenedEvent"`}},
		{`{"data":{` + closerRepo + `,"node":{"__typename":"ClosedEvent","stateReason":null,"closer":{"__typename":"PullRequest",
			"merged":null,"baseRefName":"main","baseRepository":{"nameWithOwner":"o/r"}}}}}`,
			[]string{"closed-event-node-id confirmed", `closed-state-reason refuted: a ClosedEvent's stateReason was ""`,
				"closer-shape refuted: the closer was a PullRequest, with merged filled false, baseRefName true and baseRepository true"}},
		{`{"data":{` + closerRepo + `,"node":{"__typename":"ClosedEvent","stateReason":"COMPLETED","closer":{"__typename":"ProjectV2"}}}}`,
			[]string{"closed-event-node-id confirmed", "closed-state-reason confirmed", `closer-shape refuted: the closer was a "ProjectV2"`}},
		{`{"data":{` + closerRepo + `,"node":{"__typename":"ClosedEvent","stateReason":"COMPLETED","closer":{"__typename":"Commit","repository":null}}}}`,
			[]string{"closed-event-node-id confirmed", "closed-state-reason confirmed", "closer-shape refuted: the closer was a Commit, with repository filled false"}},
		{`{"data":{` + closerRepo + `,"node":{"__typename":"ClosedEvent","stateReason":"COMPLETED","closer":null}},
			"errors":[{"type":"INSUFFICIENT_SCOPES","path":["node","closer"],"message":"scopes"}]}`,
			[]string{"closed-event-node-id confirmed", "closed-state-reason confirmed",
				"closer-forbidden refuted: the closer read answered INSUFFICIENT_SCOPES with a null closer"}},
		{`{"data":{` + closerRepo + `,"node":null},"errors":[{"path":["node"],"message":"Something went wrong"}]}`, nil},
	} {
		c, o := graphQLAnswers(t, tc.answer), &observations{}
		c.Observer = o
		_, _ = c.ClosingCloser(context.Background(), "o", "r", "CE_1")
		if !reflect.DeepEqual(o.got, tc.want) {
			t.Errorf("%s observed\n%q; want\n%q", tc.answer, o.got, tc.want)
		}
	}
}

// evidenceServer answers a created child, #7, an empty listing of issues,
// a timeline with the App's labeled event for label a alone, a removal
// event that carries issue_type, a sub-issue list with a closed child that
// has no state_reason, and an add of assignees with a 422.
func evidenceServer(t *testing.T) *Client {
	t.Helper()
	return newClientWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch path := strings.TrimPrefix(r.URL.Path, "/repos/o/r"); {
		case r.Method == http.MethodPost && path == "/issues":
			w.WriteHeader(http.StatusCreated)
			out = map[string]any{"id": 70, "number": 7, "created_at": "2026-12-01T10:00:00Z"}
		case path == "/issues":
			out = []any{}
		case path == "/issues/7/timeline":
			app := map[string]any{"login": "issuedog[bot]", "type": "Bot"}
			out = []any{
				map[string]any{"id": 1, "event": "labeled", "actor": app, "label": map[string]any{"name": "a"}, "created_at": "2026-12-01T10:00:00Z"},
				map[string]any{"id": 2, "event": "issue_type_removed", "actor": app, "created_at": "2026-12-01T10:00:00Z",
					"issue_type": map[string]any{"id": 5, "name": "Bug"}, "prev_issue_type": map[string]any{"id": 5, "name": "Bug"}},
			}
		case path == "/issues/1/sub_issues":
			out = []any{map[string]any{"number": 3, "state": "closed", "repository_url": "https://api.github.com/repos/o/r"}}
		case path == "/issues/1/assignees":
			w.WriteHeader(http.StatusUnprocessableEntity)
			out = map[string]any{"message": "Validation Failed"}
		default:
			_, _ = io.ReadAll(r.Body)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
}

// A poll covering a child's creation that leaves it out refutes
// new-issue-listed, and a child whose label events miss one of its labels
// refutes create-writes-label-events. A removal event that carries
// issue_type refutes its shape, naming it; a sub-issue list's closed child
// with no state_reason refutes sub-issues-state-reason; and an add of
// assignees answered with a 422 refutes assign-unassignable.
func TestEvidenceRefuted(t *testing.T) {
	t.Parallel()
	c, o := evidenceServer(t), &observations{}
	c.Observer = o
	ctx := context.Background()
	if _, err := c.CreateChild(ctx, "o", "r", NewChild{Title: "T", Labels: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.IssuesSince(ctx, "o", "r", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CheckLabels(ctx, "o", "r", 7, []string{"a", "b"}, "issuedog", nil, func(int64) bool { return false }, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SubIssues(ctx, "o", "r", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddAssignees(ctx, "o", "r", 1, []string{"bob"}); err == nil {
		t.Error("an add answered 422 gave no error")
	}
	want := []string{
		"new-issue-listed refuted: a poll since 2026-12-01T09:00:00Z, before a child's creation at 2026-12-01T10:00:00Z, didn't list it",
		`issue-type-removed-shape refuted: an issue_type_removed event carried issue_type "Bug" beside prev_issue_type`,
		"create-writes-label-events refuted: a created child showed no event of the App's for a label",
		`sub-issues-state-reason refuted: a sub-issue list gave a closed child the state_reason ""`,
		"assign-unassignable refuted: assigning a login answered 422",
	}
	if !reflect.DeepEqual(o.got, want) {
		t.Errorf("observed\n%q; want\n%q", o.got, want)
	}
}

// An issue filed with no labels and no type, such as the digest, is no
// child: a poll that leaves it out observes nothing.
func TestEvidenceNoChild(t *testing.T) {
	t.Parallel()
	c, o := evidenceServer(t), &observations{}
	c.Observer = o
	ctx := context.Background()
	if _, err := c.CreateIssue(ctx, "o", "r", "Digest", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.IssuesSince(ctx, "o", "r", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if o.got != nil {
		t.Errorf("observed %q; want nothing", o.got)
	}
}

// listedServer answers a created child, #7, a listing of issues that lists
// it, a timeline with the App's labeled event for its label a, and a
// sub-issue list of #1 that shows it.
func listedServer(t *testing.T) *Client {
	t.Helper()
	return newClientWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch path := strings.TrimPrefix(r.URL.Path, "/repos/o/r"); {
		case r.Method == http.MethodPost && path == "/issues":
			w.WriteHeader(http.StatusCreated)
			out = map[string]any{"id": 70, "number": 7, "created_at": "2026-12-01T10:00:00Z"}
		case path == "/issues":
			out = []any{map[string]any{"id": 70, "number": 7, "updated_at": "2026-12-01T10:00:00Z"}}
		case path == "/issues/7/timeline":
			app := map[string]any{"login": "issuedog[bot]", "type": "Bot"}
			out = []any{map[string]any{"id": 1, "event": "labeled", "actor": app, "label": map[string]any{"name": "a"}, "created_at": "2026-12-01T10:00:00Z"}}
		case path == "/issues/1/sub_issues":
			out = []any{map[string]any{"id": 70, "number": 7, "state": "open", "repository_url": "https://api.github.com/repos/o/r"}}
		default:
			_, _ = io.ReadAll(r.Body)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
}

// A child the App files under no parent is forgotten once a poll covering
// its creation lists it and its label events are read, with no
// new-issue-listed confirmed, as no sub-issue list shows it; a child with a
// parent is kept until its parent's sub-issue list shows it too, which
// confirms new-issue-listed.
func TestEvidenceChildForgotten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		noParent bool
		kept     []int // children kept after the poll and the label read
		want     []string
	}{
		{true, nil, []string{"create-writes-label-events confirmed"}},
		{false, []int{7}, []string{"create-writes-label-events confirmed", "new-issue-listed confirmed"}},
	} {
		c, o := listedServer(t), &observations{}
		c.Observer = o
		ctx := context.Background()
		if _, err := c.CreateChild(ctx, "o", "r", NewChild{Title: "T", Labels: []string{"a"}, NoParent: tc.noParent}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.IssuesSince(ctx, "o", "r", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CheckLabels(ctx, "o", "r", 7, []string{"a"}, "issuedog", nil, func(int64) bool { return false }, nil, nil); err != nil {
			t.Fatal(err)
		}
		var kept []int
		for _, ch := range c.ev.children {
			kept = append(kept, ch.number)
		}
		if !reflect.DeepEqual(kept, tc.kept) {
			t.Errorf("with no parent %t, the children kept after a poll and a label read are %v; want %v", tc.noParent, kept, tc.kept)
		}
		if _, err := c.SubIssues(ctx, "o", "r", 1); err != nil {
			t.Fatal(err)
		}
		if len(c.ev.children) != 0 {
			t.Errorf("with no parent %t, %d children are kept after the parent's sub-issue list; want none", tc.noParent, len(c.ev.children))
		}
		if !reflect.DeepEqual(o.got, tc.want) {
			t.Errorf("with no parent %t, observed\n%q; want\n%q", tc.noParent, o.got, tc.want)
		}
	}
}

// Observe tells of each subject of a key once, and keeps only the newest
// maxTold of them: one seen again after maxTold newer ones is told of
// again, while a newer one isn't, and another key's subjects are kept
// apart.
func TestObserveToldBounded(t *testing.T) {
	t.Parallel()
	o := &observations{}
	c := &Client{Observer: o}
	c.Observe("closed-event-node-id", "CE_0", true, "")
	c.Observe("closer-shape", "CE_0", true, "")
	for i := 1; i <= maxTold; i++ {
		c.Observe("closed-event-node-id", "CE_"+strconv.Itoa(i), true, "")
	}
	if n := len(o.got); n != maxTold+2 {
		t.Fatalf("observed %d times after %d distinct subjects; want %d", n, maxTold+2, maxTold+2)
	}
	if n := len(c.ev.told["closed-event-node-id"].seen); n != maxTold {
		t.Errorf("kept %d subjects of a key; want at most %d", n, maxTold)
	}
	c.Observe("closed-event-node-id", "CE_"+strconv.Itoa(maxTold), true, "")
	c.Observe("closer-shape", "CE_0", true, "")
	if n := len(o.got); n != maxTold+2 {
		t.Errorf("observed %d times after a kept subject again; want %d", n, maxTold+2)
	}
	c.Observe("closed-event-node-id", "CE_0", true, "")
	if n := len(o.got); n != maxTold+3 {
		t.Errorf("observed %d times after a forgotten subject again; want %d", n, maxTold+3)
	}
	if n := len(c.ev.told["closed-event-node-id"].seen); n != maxTold {
		t.Errorf("kept %d subjects of a key after one told again; want %d", n, maxTold)
	}
}

// The client keeps the App's check runs known for only the newest maxTold
// commits and names: posting on one more forgets the oldest's, which a
// listing then can't find missing, while a kept one's still can.
func TestEvidenceCheckRunsBounded(t *testing.T) {
	t.Parallel()
	o := &observations{}
	c := &Client{Observer: o, appID: 7}
	sha := func(i int) string { return "sha" + strconv.Itoa(i) }
	c.evidencePosted("o", "r", "", CheckRun{ID: 1, HeadSHA: sha(0), Name: VerifyCheck, AppID: 7})
	c.evidencePosted("o", "r", "", CheckRun{ID: 2, HeadSHA: sha(0), Name: VerifyCheck, AppID: 7})
	for i := 1; i <= maxTold; i++ {
		c.evidencePosted("o", "r", "", CheckRun{ID: int64(2*i + 1), HeadSHA: sha(i), Name: VerifyCheck, AppID: 7})
		c.evidencePosted("o", "r", "", CheckRun{ID: int64(2*i + 2), HeadSHA: sha(i), Name: VerifyCheck, AppID: 7})
	}
	if n := len(c.ev.runs); n != maxTold {
		t.Fatalf("kept the runs of %d commits and names; want %d", n, maxTold)
	}
	if _, ok := c.ev.runs[checkRunsKey("o", "r", sha(0), VerifyCheck)]; ok {
		t.Errorf("kept the oldest commit's runs after %d newer ones", maxTold)
	}
	c.evidenceCheckRuns("o", "r", sha(0), VerifyCheck, []CheckRun{{ID: 2, HeadSHA: sha(0), Name: VerifyCheck, AppID: 7}})
	c.evidenceCheckRuns("o", "r", sha(maxTold), VerifyCheck, []CheckRun{{ID: 2*maxTold + 2, HeadSHA: sha(maxTold), Name: VerifyCheck, AppID: 7}})
	want := []string{"check-runs-app-id-filter confirmed", "check-runs-app-id-filter confirmed", "check-run-external-id confirmed",
		"check-runs-filter-all refuted: a commit with 2 of the App's runs of one name known listed 1"}
	if !reflect.DeepEqual(o.got, want) {
		t.Errorf("observed %q; want %q", o.got, want)
	}
	if n := len(c.ev.runs); n != maxTold {
		t.Errorf("kept the runs of %d commits and names after listing a forgotten one; want %d", n, maxTold)
	}
}
