package githubtest

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	gogithub "github.com/google/go-github/v92/github"

	"github.com/mertenvg/issuedog/internal/github"
)

func TestRemoveReaction(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	id := f.AddComment(f.AddIssue("owner", "Title", "body"), "owner", "hi")
	f.AddReaction(id, "owner", "heart")
	up := f.AddReaction(id, "owner", "+1")
	if !f.RemoveReaction(id, up) {
		t.Errorf("RemoveReaction = false, want true for a reaction that's there")
	}
	if f.RemoveReaction(id, up) {
		t.Errorf("RemoveReaction = true, want false once it's gone")
	}
	if got := f.State().Issues[0].Comments[0].Reactions; !reflect.DeepEqual(got, []string{"owner heart"}) {
		t.Errorf("reactions = %q, want only the other one left", got)
	}
}

// The App's reaction to a comment is removed by its ID; removing it again,
// or one the comment never had, is a 404.
func TestDeleteReaction(t *testing.T) {
	t.Parallel()
	f := New(t, "o/r", "issuedog")
	id := f.AddComment(f.AddIssue("owner", "Title", "body"), "owner", "hi")
	f.AddReaction(id, "owner", "heart")
	var r gogithub.Reaction
	if status, msg := pullDo(t, f, "POST", fmt.Sprintf("repos/o/r/issues/comments/%d/reactions", id), map[string]string{"content": "eyes"}, &r); status != http.StatusCreated {
		t.Fatalf("react: %d %s", status, msg)
	}
	path := fmt.Sprintf("repos/o/r/issues/comments/%d/reactions/%d", id, r.GetID())
	if status, msg := pullDo(t, f, "DELETE", path, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete: %d %s; want 204", status, msg)
	}
	if status, _ := pullDo(t, f, "DELETE", path, nil, nil); status != http.StatusNotFound {
		t.Errorf("delete again: %d; want 404", status)
	}
	if got := f.State().Issues[0].Comments[0].Reactions; !reflect.DeepEqual(got, []string{"owner heart"}) {
		t.Errorf("reactions = %q, want only the other one left", got)
	}
}

// A line comment of a submitted review takes the App's reactions on its own
// endpoints: a repeat answers 200 with the one it has, and a removed one is
// gone, and a 404 when removed again. A pending review's comment, whose ID
// is two past the first's, isn't found.
func TestLineCommentReactions(t *testing.T) {
	t.Parallel()
	f, _ := pullFake(t, "a")
	n := pullOpen(t, f, "A", "a", "main", "")
	f.ReviewPR(n, "owner", github.ReviewCommented, "", []ReviewLine{{Path: "a.go", Line: 1, Body: "here"}})
	f.DraftReview(n, "owner", []ReviewLine{{Path: "a.go", Line: 2, Body: "draft"}})
	var lines []*gogithub.PullRequestComment
	if status, msg := pullDo(t, f, "GET", fmt.Sprintf("repos/o/r/pulls/%d/comments", n), nil, &lines); status != http.StatusOK || len(lines) != 1 {
		t.Fatalf("list: %d %s, %d comments; want 200 and 1", status, msg, len(lines))
	}
	id := lines[0].GetID()
	react := func(content string) (int, int64) {
		t.Helper()
		var r gogithub.Reaction
		status, msg := pullDo(t, f, "POST", fmt.Sprintf("repos/o/r/pulls/comments/%d/reactions", id), map[string]string{"content": content}, &r)
		if status >= 300 {
			t.Fatalf("react %s: %d %s", content, status, msg)
		}
		return status, r.GetID()
	}
	status, eyes := react("eyes")
	if status != http.StatusCreated {
		t.Errorf("react: %d; want 201", status)
	}
	if again, same := react("eyes"); again != http.StatusOK || same != eyes {
		t.Errorf("react again: %d, ID %d; want 200 and %d", again, same, eyes)
	}
	react("+1")
	if got := f.ReviewCommentReactions(id); !reflect.DeepEqual(got, []string{"issuedog[bot] +1", "issuedog[bot] eyes"}) {
		t.Errorf("reactions = %q", got)
	}
	path := fmt.Sprintf("repos/o/r/pulls/comments/%d/reactions/%d", id, eyes)
	if status, msg := pullDo(t, f, "DELETE", path, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete: %d %s; want 204", status, msg)
	}
	if status, _ := pullDo(t, f, "DELETE", path, nil, nil); status != http.StatusNotFound {
		t.Errorf("delete again: %d; want 404", status)
	}
	if got := f.ReviewCommentReactions(id); !reflect.DeepEqual(got, []string{"issuedog[bot] +1"}) {
		t.Errorf("reactions = %q, want only the 👍 left", got)
	}
	if status, _ := pullDo(t, f, "POST", fmt.Sprintf("repos/o/r/pulls/comments/%d/reactions", id+2), map[string]string{"content": "eyes"}, nil); status != http.StatusNotFound {
		t.Errorf("react to a pending review's comment: %d; want 404", status)
	}
}
