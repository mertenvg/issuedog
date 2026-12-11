package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
)

// CreateIssue fails rather than report an issue number GitHub didn't give,
// and a good answer is no error.
func TestCreateIssueChecksNumber(t *testing.T) {
	ctx := context.Background()
	server := func(created string) *Client {
		return newClientWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method+" "+r.URL.Path != "POST /repos/o/r/issues" {
				w.WriteHeader(http.StatusNotFound)
				created = `{"message":"Not Found"}`
			}
			if _, err := io.WriteString(w, created); err != nil {
				t.Errorf("reply to %s %s: %v", r.Method, r.URL.Path, err)
			}
		}))
	}
	if _, err := server(`{"title":"issuedog digest"}`).CreateIssue(ctx, "o", "r", "issuedog digest", ""); !errors.Is(err, errNoNumber) {
		t.Errorf("no number: err = %v, want %v", err, errNoNumber)
	}
	if n, err := server(`{"number":8}`).CreateIssue(ctx, "o", "r", "issuedog digest", ""); err != nil || n != 8 {
		t.Errorf("CreateIssue = %d, %v; want 8", n, err)
	}
}
