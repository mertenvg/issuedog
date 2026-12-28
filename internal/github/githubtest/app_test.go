package githubtest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/github"
)

func TestSnapshotOfTransferredIssue(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	f.AddIssue("owner", "Moved", "")
	f.AddIssue("owner", "Here", "")
	f.Transfer(1, "o/elsewhere")
	f.Transfer(2, "O/R") // its own repo, in another case
	c := f.Client(t)
	if _, err := c.Snapshot(context.Background(), "o", "r", 1); !errors.Is(err, github.ErrTransferred) {
		t.Errorf("Snapshot of a transferred issue: %v, want ErrTransferred", err)
	}
	if _, err := c.Snapshot(context.Background(), "o", "r", 2); err != nil {
		t.Errorf("Snapshot of an issue in its repo: %v", err)
	}
}

func TestIssuesSinceAndClose(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	f.AddIssue("owner", "One", "")
	f.AddIssue("owner", "Two", "")
	f.Close(1) // now the newest
	c := f.Client(t)
	all, err := c.IssuesSince(context.Background(), "o", "r", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, is := range all {
		got = append(got, is.GetNumber())
	}
	if !reflect.DeepEqual(got, []int{2, 1}) || all[1].GetState() != "closed" {
		t.Errorf("issues = %v, want 2 then 1, closed, oldest update first", got)
	}
	since, err := c.IssuesSince(context.Background(), "o", "r", all[1].GetUpdatedAt().Time)
	if err != nil || len(since) != 1 || since[0].GetNumber() != 1 {
		t.Errorf("issues since #1's update = %v, %v; want #1 alone", since, err)
	}
	open, _, err := c.Issues.ListByRepo(context.Background(), "o", "r", nil)
	if err != nil || len(open) != 1 || open[0].GetNumber() != 2 {
		t.Errorf("open issues = %v, %v; want #2 alone", open, err)
	}
}

func TestRepoLabels(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	f.AddRepoLabel("Stage:Intake")
	created, err := github.EnsureLabels(context.Background(), f.Client(t), "o", "r", github.LabelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(created, "stage:intake") || !slices.Contains(created, "stage:held") {
		t.Errorf("created %v, want every label but stage:intake", created)
	}
	if got := f.RepoLabels(); got[0] != "Stage:Intake" || len(got) != len(created)+1 {
		t.Errorf("repo labels = %v, want Stage:Intake and the %d created", got, len(created))
	}
	// State has them too, sorted, with their colors and descriptions.
	st := f.State().RepoLabels
	if len(st) != len(created)+1 || !slices.IsSorted(st) || !slices.Contains(st, "stage:held 000000 Paused by the owner") {
		t.Errorf("State().RepoLabels = %q, want every label, sorted, stage:held's with its color and description", st)
	}
	again, err := github.EnsureLabels(context.Background(), f.Client(t), "o", "r", github.LabelOptions{})
	if err != nil || len(again) != 0 {
		t.Errorf("EnsureLabels again created %v, %v; want none", again, err)
	}
	if _, _, err := f.Client(t).Issues.CreateLabel(context.Background(), "o", "r", gogithub.CreateIssueLabelRequest{Name: "STAGE:HELD"}); err == nil {
		t.Error("creating a label that exists in another case succeeded, want a 422")
	}
}

func TestPermission(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	f.SetPermission("Owner", "admin")
	f.SetPermission("reader", "read")
	access := authority.GitHub{API: f.Client(t).Client, Owner: "o", Repo: "r"}
	for login, want := range map[string]string{"owner": "admin", "reader": "read", "stranger": "none"} {
		if got, _, err := access.Permission(context.Background(), login); err != nil || got != want {
			t.Errorf("Permission(%s) = %q, %v; want %q", login, got, err, want)
		}
	}
}

func TestRequestLog(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	n := f.AddIssue("owner", "Title", "body")
	c := f.Client(t)
	for range 2 {
		if _, _, err := c.Issues.Get(context.Background(), "o", "r", n); err != nil {
			t.Fatal(err)
		}
	}
	f.FailWriteAfter(1)
	if _, _, err := c.Issues.AddLabelsToIssue(context.Background(), "o", "r", n, []string{"x"}); err == nil {
		t.Fatal("the failed write succeeded")
	}
	var got []Request
	for _, r := range f.Requests() {
		if r.Path != "/app/installations/1/access_tokens" {
			got = append(got, r)
		}
	}
	want := []Request{
		{Method: "GET", Path: "/issues/1", Status: 200, Authorization: "token fake-token-1"},
		{Method: "GET", Path: "/issues/1", Status: 304, Conditional: true, Authorization: "token fake-token-1"},
		{Method: "POST", Path: "/issues/1/labels", Status: 500, Authorization: "token fake-token-1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %+v, want %+v", got, want)
	}
}

// The repo installation endpoint, like GET /app, needs the App's JWT: an
// installation token gets a 401. With the JWT, the fake's own repo is
// installation 1 and any other a 404.
func TestRepoInstallationNeedsTheJWT(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	ctx, c := context.Background(), f.Client(t)
	_, resp, err := c.Apps.GetRepositoryInstallation(ctx, "o", "r")
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the lookup with an installation token = %v, %v; want a 401", resp, err)
	}
	if id, err := c.RepositoryInstallation(ctx, "o", "r"); id != 1 || err != nil {
		t.Errorf("RepositoryInstallation(o/r) = %d, %v; want 1", id, err)
	}
	if id, err := c.RepositoryInstallation(ctx, "o", "other"); id != 0 || err != nil {
		t.Errorf("RepositoryInstallation(o/other) = %d, %v; want 0", id, err)
	}
}

// The issue list's creator= keeps the issues by that login alone, in any
// case.
func TestListIssuesByCreator(t *testing.T) {
	f := New(t, "o/r", "issuedog")
	f.AddIssue("olga", "Hers", "")
	c := f.Client(t)
	filed, err := c.CreateChild(context.Background(), "o", "r", github.NewChild{Title: "Filed", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	opts := &gogithub.IssueListByRepoOptions{State: "all", Creator: "IssueDog[bot]"}
	got, _, err := c.Issues.ListByRepo(context.Background(), "o", "r", opts)
	if err != nil || len(got) != 1 || got[0].GetNumber() != filed.GetNumber() {
		t.Errorf("the App's issues = %v, %v; want #%d alone", got, err, filed.GetNumber())
	}
}

// fakeDo sends a request to the fake with this Authorization and body, and
// returns the status, and for a 201 the token answered.
func fakeDo(t *testing.T, f *Fake, method, path, auth, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, f.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", auth)
	resp, err := (&http.Client{Transport: f.Transport()}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close the body: %v", err)
		}
	}()
	var answer struct {
		Token string `json:"token"`
	}
	if resp.StatusCode == http.StatusCreated {
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, answer.Token
}

// A mint is kept with its installation ID and the repositories its body
// names, or none when it names none, and each answers a token of its own,
// the one kept for it.
func TestMintsRecordRepositories(t *testing.T) {
	t.Parallel()
	f := New(t, "o/r", "issuedog")
	status, first := fakeDo(t, f, http.MethodPost, "/app/installations/7/access_tokens", "Bearer jwt", `{"repositories":["r"]}`)
	if status != http.StatusCreated {
		t.Fatalf("the mint with repositories answered %d, want 201", status)
	}
	status, second := fakeDo(t, f, http.MethodPost, "/app/installations/1/access_tokens", "Bearer jwt", "")
	if status != http.StatusCreated {
		t.Fatalf("the mint without a body answered %d, want 201", status)
	}
	if first == second {
		t.Errorf("both mints answered %q, want two tokens", first)
	}
	want := []Mint{
		{InstallationID: 7, Repositories: []string{"r"}, Token: first},
		{InstallationID: 1, Token: second},
	}
	if got := f.Mints(); !reflect.DeepEqual(got, want) {
		t.Errorf("mints = %+v, want %+v", got, want)
	}
	if status, _ := fakeDo(t, f, http.MethodPost, "/app/installations/7/access_tokens", "token "+first, ""); status != http.StatusUnauthorized {
		t.Errorf("a mint with an installation token answered %d, want 401", status)
	}
	if got := len(f.Mints()); got != 2 {
		t.Errorf("%d mints kept, want the refused one left out", got)
	}
}

// DELETE /installation/token takes the installation token as its
// Authorization: a 204 for one the fake minted, logged with it, and a 401
// for one it never did.
func TestRevokeInstallationToken(t *testing.T) {
	t.Parallel()
	f := New(t, "o/r", "issuedog")
	_, token := fakeDo(t, f, http.MethodPost, "/app/installations/7/access_tokens", "Bearer jwt", "")
	if status, _ := fakeDo(t, f, http.MethodDelete, "/installation/token", "token "+token, ""); status != http.StatusNoContent {
		t.Errorf("revoking a minted token answered %d, want 204", status)
	}
	want := Request{Method: http.MethodDelete, Path: "/installation/token", Status: http.StatusNoContent, Authorization: "token " + token}
	if got := f.Requests(); len(got) == 0 || got[len(got)-1] != want {
		t.Errorf("requests = %+v, want the last %+v", got, want)
	}
	_, token = fakeDo(t, f, http.MethodPost, "/app/installations/7/access_tokens", "Bearer jwt", "")
	if status, _ := fakeDo(t, f, http.MethodDelete, "/installation/token", "Bearer "+token, ""); status != http.StatusNoContent {
		t.Errorf("revoking a minted token as Bearer answered %d, want 204", status)
	}
	want = Request{Method: http.MethodDelete, Path: "/installation/token", Status: http.StatusNoContent, Authorization: "Bearer " + token}
	if got := f.Requests(); len(got) == 0 || got[len(got)-1] != want {
		t.Errorf("requests = %+v, want the last %+v", got, want)
	}
	if status, _ := fakeDo(t, f, http.MethodDelete, "/installation/token", "token never-minted", ""); status != http.StatusUnauthorized {
		t.Errorf("revoking a token never minted answered %d, want 401", status)
	}
}
