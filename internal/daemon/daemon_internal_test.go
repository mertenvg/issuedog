package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/state"
)

// The fake's clock can't put two edits in one second, so this pins that a
// kept history is used only for the same last edit and the same body.
func TestHistoriesKeyedOnEditAndBody(t *testing.T) {
	t.Parallel()
	f := githubtest.New(t, "o/r", "issuedog")
	f.AddIssue("owner", "Issue", "body")
	f.EditComment(f.AddComment(1, "owner", "x"), "owner", "y")
	client := f.Client(t)
	s, err := client.Snapshot(context.Background(), "o", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	c := s.Comments[0]
	need := []content{{node: c.Node, edit: c.Edit, body: c.Body}}
	for _, tc := range []struct {
		name string
		kept kept
		hit  bool
	}{
		{"same edit and body", kept{at: c.Edit.At, body: c.Body}, true},
		{"same edit, another body", kept{at: c.Edit.At, body: "z"}, false},
		{"same body, another edit", kept{at: c.Edit.At.Add(-time.Second), body: c.Body}, false},
	} {
		before := f.HistoryQueries()
		if _, err := (histories{c.Node: tc.kept}).read(context.Background(), client, need); err != nil {
			t.Fatal(err)
		}
		if hit := f.HistoryQueries() == before; hit != tc.hit {
			t.Errorf("%s: used the kept history = %t, want %t", tc.name, hit, tc.hit)
		}
	}
}

// The fake can delete an issue, but not answer 410. A transfer shows as
// github.ErrTransferred, or as the 404 of the GET our client follows
// GitHub's 301 with. A RedirectionError, even a 301's, never reaches gone
// from our client, so it's no sign of a gone issue, and is read again
// (#239).
func TestGone(t *testing.T) {
	t.Parallel()
	status := func(code int) error {
		return fmt.Errorf("snapshot: %w", &gogithub.ErrorResponse{Response: &http.Response{StatusCode: code}})
	}
	// A RedirectionError's Error needs its Response's Request, so a failure
	// message can print it (#413).
	redirect := func(code int) error {
		req := &http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: "https", Host: "api.github.com", Path: "/repos/o/r/issues/1"}}
		return fmt.Errorf("snapshot: %w", &gogithub.RedirectionError{Response: &http.Response{StatusCode: code, Request: req}, StatusCode: code})
	}
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{status(http.StatusNotFound), true},
		{status(http.StatusGone), true},
		{redirect(http.StatusMovedPermanently), false},
		{fmt.Errorf("snapshot: %w", github.ErrTransferred), true},
		{status(http.StatusInternalServerError), false},
		{redirect(http.StatusFound), false},
		{errors.New("boom"), false},
		{nil, false},
	} {
		if got := gone(tc.err); got != tc.want {
			t.Errorf("gone(%v) = %t, want %t", tc.err, got, tc.want)
		}
	}
}

// The fake's clock moves a second per change, so it can't change an issue
// or comment in the second the snapshot was read; this pins those rules.
func TestChangedInTheSameSecond(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	s := &github.Snapshot{UpdatedAt: at, Body: "body", Labels: []string{"stage:ready", "priority:p2"},
		Comments: []github.Comment{{ID: 7, Body: "hi", UpdatedAt: at}}}
	issue := func(sec int, body string, labels ...string) *gogithub.Issue {
		is := &gogithub.Issue{UpdatedAt: &gogithub.Timestamp{Time: at.Add(time.Duration(sec) * time.Second)}, Body: &body}
		for _, l := range labels {
			is.Labels = append(is.Labels, &gogithub.Label{Name: l})
		}
		return is
	}
	for _, tc := range []struct {
		name  string
		issue *gogithub.Issue
		want  bool
	}{
		{"same, labels in another order and case", issue(0, "body", "Priority:P2", "stage:ready"), false},
		{"older", issue(-1, "other"), false},
		{"newer", issue(1, "body", "stage:ready", "priority:p2"), true},
		{"same second, another body", issue(0, "other", "stage:ready", "priority:p2"), true},
		{"same second, another label", issue(0, "body", "stage:ready"), true},
		{"same second, another title", func() *gogithub.Issue {
			is := issue(0, "body", "stage:ready", "priority:p2")
			is.Title = new("Renamed")
			return is
		}(), true},
		{"same second, a type", func() *gogithub.Issue {
			is := issue(0, "body", "stage:ready", "priority:p2")
			is.Type = &gogithub.IssueType{Name: new("Bug")}
			return is
		}(), true},
		{"same second, a parent", func() *gogithub.Issue {
			is := issue(0, "body", "stage:ready", "priority:p2")
			is.ParentIssueURL = new("https://api.github.com/repos/o/r/issues/3")
			return is
		}(), true},
		{"same second, an empty parent", func() *gogithub.Issue {
			is := issue(0, "body", "stage:ready", "priority:p2")
			is.ParentIssueURL = new("")
			return is
		}(), false},
		{"same second, an assignee", func() *gogithub.Issue {
			is := issue(0, "body", "stage:ready", "priority:p2")
			is.Assignees = []*gogithub.User{{Login: new("owner")}}
			return is
		}(), true},
	} {
		if got := changed(s, tc.issue); got != tc.want {
			t.Errorf("%s: changed = %t, want %t", tc.name, got, tc.want)
		}
	}
	// A list without parent_issue_url says nothing of the parent, so a
	// sub-issue at the cursor isn't read again on every pass.
	sub := *s
	sub.Parent = 3
	if changed(&sub, issue(0, "body", "stage:ready", "priority:p2")) {
		t.Error("a sub-issue listed with no parent URL is changed, want unchanged")
	}
	// Assignees compare as a set, in any case, as GitHub's logins do (#191).
	assigned := *s
	assigned.Assignees = []string{"Owner", "bob"}
	same := issue(0, "body", "stage:ready", "priority:p2")
	same.Assignees = []*gogithub.User{{Login: new("bob")}, {Login: new("owner")}}
	if changed(&assigned, same) {
		t.Error("the same assignees in another order and case are changed, want unchanged")
	}
	if !changed(&assigned, issue(0, "body", "stage:ready", "priority:p2")) {
		t.Error("an issue listed with its assignees gone isn't changed, want changed")
	}
	if !changed(nil, issue(0, "body")) {
		t.Error("an issue with no snapshot isn't changed, want changed")
	}
	comment := func(id int64, sec int, body string) *gogithub.IssueComment {
		return &gogithub.IssueComment{ID: &id, Body: &body, UpdatedAt: &gogithub.Timestamp{Time: at.Add(time.Duration(sec) * time.Second)}}
	}
	for _, tc := range []struct {
		name    string
		comment *gogithub.IssueComment
		want    bool
	}{
		{"same", comment(7, 0, "hi"), false},
		{"new", comment(8, 0, "hi"), true},
		{"newer", comment(7, 1, "hi"), true},
		{"same second, another body", comment(7, 0, "edited"), true},
	} {
		if got := commentChanged(s, tc.comment); got != tc.want {
			t.Errorf("comment %s: changed = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// overridesMain is main's config for the reload tests: the planner runs
// sonnet, and opus and haiku are allowed too.
const overridesMain = "types: labels\nmodels: {allowed: [opus, sonnet, haiku]}\nstages: {model: {planner: sonnet}}\n"

// plannerOpus overrides the planner's model with opus, as settings issue
// #7 recorded.
var plannerOpus = []config.Override{{Key: "stages.model.planner", Value: "opus", Issue: 7, By: "owner", At: githubtest.Start}}

// overridesDaemon is a daemon whose clone syncs from an origin with main's
// config cfg, and commit, which commits a new config on main.
func overridesDaemon(t *testing.T, cfg string) (d *Daemon, commit func(cfg string)) {
	t.Helper()
	f := githubtest.New(t, "o/r", "issuedog")
	f.SetPermission("owner", "admin")
	dir := t.TempDir()
	work, origin := filepath.Join(dir, "work"), filepath.Join(dir, "origin.git")
	humanCheckGit(t, dir, "init", "--quiet", "--bare", "--initial-branch=main", origin)
	humanCheckGit(t, dir, "init", "--quiet", "--initial-branch=main", work)
	commit = func(cfg string) {
		for path, content := range map[string]string{".github/CODEOWNERS": "* @owner\n", config.Path: cfg} {
			full := filepath.Join(work, path)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		humanCheckGit(t, work, "add", ".")
		humanCheckGit(t, work, "commit", "--quiet", "--allow-empty", "-m", "config")
		humanCheckGit(t, work, "push", "--quiet", origin, "main")
	}
	commit(cfg)
	st := &Step{Applier: &Applier{Client: f.Client(t), Owner: "o", Repo: "r", AppSlug: "issuedog"}}
	return &Daemon{Step: st, Clone: repo.New(origin, filepath.Join(dir, "r.git"))}, commit
}

// With no overrides, a reload yields main's config as Parse gives it, and
// logs nothing about overrides.
func TestReloadNoOverrides(t *testing.T) {
	d, _ := overridesDaemon(t, overridesMain)
	stop := logtest.Capture(t, logr.All)
	d.reload(context.Background())
	logs := stop()
	want, err := config.Parse([]byte(overridesMain))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Config, want) {
		t.Errorf("config after the reload = %+v; want main's %+v", d.Config, want)
	}
	if strings.Contains(logs, "installation settings") {
		t.Errorf("logs %q; want none about overrides", logs)
	}
	if d.Overrides() != nil {
		t.Errorf("Overrides() = %+v; want none", d.Overrides())
	}
}

// With overrides, each reload applies them over main's config and logs
// which it applied, and a run's settings start from the merged values, so
// a model: label on the issue still wins.
func TestReloadOverrides(t *testing.T) {
	d, _ := overridesDaemon(t, overridesMain)
	d.overrides = plannerOpus
	for pass := range 2 {
		stop := logtest.Capture(t, logr.All)
		d.reload(context.Background())
		logs := stop()
		if got := d.Config.Stages.Model.Planner; got != "opus" {
			t.Errorf("reload %d: stages.model.planner %q; want the override's opus", pass, got)
		}
		if want := "o/r: applying 1 installation settings override: stages.model.planner=opus (#7)"; strings.Count(logs, want) != 1 {
			t.Errorf("reload %d: logs %q; want %q once", pass, logs, want)
		}
	}
	for _, tc := range []struct {
		labels []string
		want   string
	}{{nil, "opus"}, {[]string{"model:haiku"}, "haiku"}} {
		s, err := state.RunSettings(state.Planner, tc.labels, d.Config, 1)
		if err != nil {
			t.Fatal(err)
		}
		if s.Model != tc.want {
			t.Errorf("the planner's model with labels %v = %q; want %q", tc.labels, s.Model, tc.want)
		}
	}
}

// SetOverrides validates a set against main's last good config: a set it
// refuses returns the reason and changes nothing, and one it takes swaps
// the merged config in at once, before any reload, and stays for each
// reload after.
func TestSetOverrides(t *testing.T) {
	d, _ := overridesDaemon(t, overridesMain)
	if err := d.SetOverrides(plannerOpus); err == nil {
		t.Error("SetOverrides before any config loaded: no error")
	}
	d.reload(context.Background())
	before := d.Config
	bad := []config.Override{{Key: "stages.model.planner", Value: "gpt", Issue: 8, By: "owner", At: githubtest.Start}}
	err := d.SetOverrides(bad)
	if err == nil || !strings.Contains(err.Error(), "override stages.model.planner") || !strings.Contains(err.Error(), `"gpt" is not in models.allowed`) {
		t.Errorf("SetOverrides with a model not allowed: %v; want the reason, naming the key", err)
	}
	if d.Config != before || d.Overrides() != nil {
		t.Errorf("after the refused set: config %p and overrides %+v; want %p and none", d.Config, d.Overrides(), before)
	}
	if err := d.SetOverrides(plannerOpus); err != nil {
		t.Fatal(err)
	}
	if d.Config.Stages.Model.Planner != "opus" || !reflect.DeepEqual(d.Overrides(), plannerOpus) {
		t.Errorf("after the set: planner %q, overrides %+v; want opus and %+v", d.Config.Stages.Model.Planner, d.Overrides(), plannerOpus)
	}
	d.reload(context.Background())
	if d.Config.Stages.Model.Planner != "opus" {
		t.Errorf("after a reload: planner %q; want the override's opus", d.Config.Stages.Model.Planner)
	}
}

// A main config that no longer validates with the overrides applied keeps
// the last good config, and the log gives the reason, naming the key.
func TestReloadOverridesBreak(t *testing.T) {
	d, commit := overridesDaemon(t, overridesMain)
	d.overrides = plannerOpus
	d.reload(context.Background())
	good := d.Config
	commit("types: labels\nmodels: {allowed: [sonnet]}\nstages: {model: {planner: sonnet}}\n")
	stop := logtest.Capture(t, logr.All)
	d.reload(context.Background())
	logs := stop()
	if d.Config != good {
		t.Errorf("config after the failed merge = %+v; want the last good %+v", d.Config, good)
	}
	if want := "loading the config of o/r from main with its 1 installation settings overrides failed, so the last good one stays: load config: override stages.model.planner: validate: "; !strings.Contains(logs, want) {
		t.Errorf("logs %q; want %q", logs, want)
	}
	if strings.Contains(logs, "applying") {
		t.Errorf("logs %q; want no applied overrides", logs)
	}
}
