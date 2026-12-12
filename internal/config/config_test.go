package config

import (
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/is"
)

func TestParse(t *testing.T) {
	c, err := Parse(nil)
	is.NoErr(t, err)
	is.Equal(t, Defaults(), c, "an empty file is the defaults")

	c, err = Parse([]byte(`
base_branch: develop
verify:
  commands: ["go vet ./...", "go test ./..."]
runs:
  model: { converse: fable, build: opus }
  effort: { build: high }
  timeouts: { build: 90m }
  max_turns: { verify: 40 }
loop: { max_attempts: 3 }
network: { allow: [api.anthropic.com, proxy.golang.org] }
`))
	is.NoErr(t, err)
	is.Equal(t, "develop", c.BaseBranch)
	is.Len(t, 2, c.Verify.Commands)
	is.Equal(t, "opus", c.Runs.Model.Of(Build))
	is.Equal(t, "", c.Runs.Model.Of(Verify))
	is.Equal(t, "high", c.Runs.Effort.Of(Build))
	is.Equal(t, 90*time.Minute, c.Runs.Timeouts.Of(Build))
	is.Equal(t, 20*time.Minute, c.Runs.Timeouts.Of(Converse), "an unset key keeps its default")
	is.Equal(t, Int(40), c.Runs.MaxTurns.Of(Verify))
	is.Equal(t, Int(3), c.Loop.MaxAttempts)
	is.Equal(t, time.Minute, c.Loop.IdleSleep)
	is.Len(t, 2, c.Network.Allow)
	is.True(t, c.App == nil, "no app section leaves the app settings empty")
}

func TestParseApp(t *testing.T) {
	c, err := Parse([]byte(`
app:
  start: npm start
  url: http://127.0.0.1:3000
  ready_timeout: 5m
`))
	is.NoErr(t, err)
	is.Equal(t, &App{Start: "npm start", URL: "http://127.0.0.1:3000", ReadyTimeout: 5 * time.Minute}, c.App)

	c, err = Parse([]byte("app: { start: npm start, url: 'http://[::1]:8080/' }"))
	is.NoErr(t, err)
	is.Equal(t, 2*time.Minute, c.App.ReadyTimeout, "ready_timeout defaults to 2m")

	c, err = Parse([]byte("app: { start: npm start, url: 'https://localhost' }"))
	is.NoErr(t, err)
	is.Equal(t, "https://localhost", c.App.URL)
}

func TestParseRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"an unknown key":      {"plan: { max_tasks: 10 }", "field plan not found"},
		"a typo":              {"loop: { max_attemps: 3 }", "max_attemps"},
		"a fraction":          {"loop: { max_attempts: 1.5 }", "not an integer"},
		"no attempts":         {"loop: { max_attempts: 0 }", "loop.max_attempts"},
		"a bad effort":        {"runs: { effort: { build: huge } }", "runs.effort.build"},
		"a bad pattern":       {`usage_limit: { pattern: "(" }`, "usage_limit.pattern"},
		"the daemon's branch": {"base_branch: issuedog/x", "base_branch"},
		"a URL as a host":     {"network: { allow: ['https://x.io'] }", "network.allow"},
		"two documents":       {"loop: {}\n---\nloop: {}", "more than one"},
		"an empty command":    {"verify: { commands: [''] }", "empty command"},
		"an empty app":        {"app: {}", "app.start"},
		"no app start":        {"app: { url: 'http://127.0.0.1:3000' }", "app.start"},
		"a blank app start":   {"app: { start: ' ', url: 'http://127.0.0.1:3000' }", "app.start"},
		"no app url":          {"app: { start: x }", "app.url"},
		"a remote app url":    {"app: { start: x, url: 'http://example.com:3000' }", "app.url"},
		"a non-HTTP app url":  {"app: { start: x, url: 'ftp://127.0.0.1:3000' }", "app.url"},
		"a bare app url":      {"app: { start: x, url: '127.0.0.1:3000' }", "app.url"},
		"a negative ready":    {"app: { start: x, url: 'http://127.0.0.1:3000', ready_timeout: -1m }", "app.ready_timeout"},
		"an unknown app key":  {"app: { start: x, url: 'http://127.0.0.1:3000', port: 3000 }", "field port not found"},
	} {
		_, err := Parse([]byte(tc.yaml))
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}

func TestParseAttention(t *testing.T) {
	c, err := Parse(nil)
	is.NoErr(t, err)
	is.Equal(t, []AttentionRule{{Why: "the daemon's own config changes", Paths: []string{".issuedog/config.yaml"}}}, c.Attention, "the default names the config")

	c, err = Parse([]byte("attention: []"))
	is.NoErr(t, err)
	is.Len(t, 0, c.Attention, "an empty list turns attention off")

	c, err = Parse([]byte(`
attention:
  - why: the merge rules live here
    paths: [/internal/mergequeue/, "*.sql"]
  - why: the docs are the spec
    paths: [docs/]
`))
	is.NoErr(t, err)
	is.Equal(t, []AttentionRule{
		{Why: "the merge rules live here", Paths: []string{"/internal/mergequeue/", "*.sql"}},
		{Why: "the docs are the spec", Paths: []string{"docs/"}},
	}, c.Attention, "a repo's list replaces the default")
}

func TestParseRefusesAttention(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"no why":           {"attention: [{ paths: [docs/] }]", "attention[0]: why is missing"},
		"a blank why":      {"attention: [{ why: ' ', paths: [docs/] }]", "attention[0]: why is missing"},
		"two lines of why": {"attention: [{ why: x, paths: [a] }, { why: \"a\\nb\", paths: [docs/] }]", "attention[1]: why has more than one line"},
		"no paths":         {"attention: [{ why: x, paths: [a] }, { why: x, paths: [b] }, { why: x }]", "attention[2]: paths is missing"},
		"empty paths":      {"attention: [{ why: x, paths: [] }]", "attention[0]: paths is missing"},
		"an empty path":    {"attention: [{ why: x, paths: [''] }]", "attention[0]: paths has an empty pattern"},
		"a bad pattern":    {"attention: [{ why: x, paths: ['a/***'] }]", "attention[0]: paths has"},
		"two patterns":     {"attention: [{ why: x, paths: ['a b'] }]", "attention[0]: paths has"},
		"a comment":        {"attention: [{ why: x, paths: ['# a'] }]", "attention[0]: paths has"},
		"an unknown key":   {"attention: [{ why: x, paths: [a], owner: y }]", "field owner not found"},
	} {
		_, err := Parse([]byte(tc.yaml))
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}

func TestAttend(t *testing.T) {
	c, err := Parse(nil)
	is.NoErr(t, err)
	got, err := c.Attend([]string{"README.md", ".issuedog/config.yaml", "x/.issuedog/config.yaml"})
	is.NoErr(t, err)
	is.Equal(t, []Attended{{Path: ".issuedog/config.yaml", Why: []string{"the daemon's own config changes"}}}, got, "the default matches the config only")

	c, err = Parse([]byte(`
attention:
  - why: docs are the spec
    paths: [docs/, "*.md"]
  - why: config
    paths: [/internal/config/**]
  - why: markdown
    paths: ["*.md"]
  - why: docs are the spec
    paths: [README.md]
`))
	is.NoErr(t, err)
	got, err = c.Attend([]string{"main.go", "internal/config/config.go", "docs/config.md", "a/docs/x.go", "README.md", "x/internal/config/y.go"})
	is.NoErr(t, err)
	is.Equal(t, []Attended{
		{Path: "internal/config/config.go", Why: []string{"config"}},
		{Path: "docs/config.md", Why: []string{"docs are the spec", "markdown"}},
		{Path: "a/docs/x.go", Why: []string{"docs are the spec"}},
		{Path: "README.md", Why: []string{"docs are the spec", "markdown"}},
	}, got, "each matched path in order, with each why once")

	c, err = Parse([]byte("attention: []"))
	is.NoErr(t, err)
	got, err = c.Attend([]string{".issuedog/config.yaml"})
	is.NoErr(t, err)
	is.Len(t, 0, got, "no rules match nothing")
}
