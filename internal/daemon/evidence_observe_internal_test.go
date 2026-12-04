package daemon

import (
	"context"
	"reflect"
	"testing"

	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// recorded is each of rec's records, as "<key> <result>".
func recorded(rec *evidence.Recorder) []string {
	var out []string
	for _, r := range rec.Records() {
		out = append(out, string(r.Key)+" "+string(r.Result))
	}
	return out
}

// observedApplier is an Applier on f's repo, o/r, whose client reports to
// a recorder of its own.
func observedApplier(t *testing.T, f *githubtest.Fake) (*Applier, *evidence.Recorder) {
	t.Helper()
	a, rec := &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}, &evidence.Recorder{}
	a.Client.Observer = rec
	return a, rec
}

// A comment by a write collaborator, as DiscAccess says, confirms
// author-association-writers when it shows COLLABORATOR, and refutes it
// when it shows NONE, even beside an issue the same login wrote as OWNER.
// Nobody DiscAccess says isn't a writer is observed.
func TestAuthorAssociationEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		author, comment string
		want            []string
	}{
		{"", "COLLABORATOR", []string{"author-association-writers confirmed"}},
		{"OWNER", "NONE", []string{"author-association-writers refuted"}},
	} {
		a, rec := observedApplier(t, githubtest.New(t, "o/r", "issuedog"))
		s := &github.Snapshot{Number: 1, Author: github.Author{Login: "owner"}, AuthorAssociation: "OWNER", Comments: []github.Comment{
			{ID: 1, Author: github.Author{Login: "eve"}, Association: "MEMBER"},
			{ID: 2, Author: github.Author{Login: "mallory"}, Association: tc.comment}}}
		if tc.author != "" {
			s.Author, s.AuthorAssociation = github.Author{Login: "Mallory"}, tc.author
		}
		who := a.discWhoOf(s, newDiscCounting())
		for _, login := range []string{"eve", "mallory"} {
			if _, err := who.writer(context.Background(), github.Author{Login: login}); err != nil {
				t.Fatal(err)
			}
		}
		if got := recorded(rec); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("a writer's %s comment recorded %q; want %q", tc.comment, got, tc.want)
		}
	}
}

// A closed event REST gives no node_id refutes closed-event-node-id, with
// no question; a reopened one observes nothing.
func TestClosingNoNodeEvidence(t *testing.T) {
	t.Parallel()
	a, rec := observedApplier(t, githubtest.New(t, "o/r", "issuedog"))
	for _, cl := range []github.Closing{{ID: 2, Reopen: true}, {ID: 3}} {
		if _, err := a.closingCloser(context.Background(), cl); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := recorded(rec), []string{"closed-event-node-id refuted"}; !reflect.DeepEqual(got, want) {
		t.Errorf("recorded %q; want %q", got, want)
	}
}

// A changed child's rewrite of its title and body has the next history
// read of its body confirm patch-title-body-edit; a rewrite of the body
// alone observes nothing.
func TestChildRewriteEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		title string
		want  []string
	}{
		{"Title", nil},
		{"New title", []string{"patch-title-body-edit confirmed"}},
	} {
		f := githubtest.New(t, "o/r", "issuedog")
		n := f.AddIssue("issuedog[bot]", "Title", "body")
		a, rec := observedApplier(t, f)
		s, err := a.Client.Snapshot(ctx, "o", "r", n)
		if err != nil {
			t.Fatal(err)
		}
		st := &Step{Applier: a}
		if _, err := st.childRewrite(ctx, s, Dirt{}, "r1", tc.title, "new body"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Client.History(ctx, []string{s.BodyNode}); err != nil {
			t.Fatal(err)
		}
		if got := recorded(rec); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("a rewrite titled %q recorded %q; want %q", tc.title, got, tc.want)
		}
	}
}
