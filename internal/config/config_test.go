package config

import (
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/is"
)

// own is the daemon's own repo in these tests.
const own = "mertenvg/issuedog"

func TestParse(t *testing.T) {
	c, err := Parse(nil, own)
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
`), own)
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
	is.Len(t, 0, c.Repos, "no repos key lists no repos")

	c, err = Parse([]byte("repos: [mertenvg/site, acme/widgets.go]"), own)
	is.NoErr(t, err)
	is.Equal(t, []string{"mertenvg/site", "acme/widgets.go"}, c.Repos)
}

func TestParseApp(t *testing.T) {
	c, err := Parse([]byte(`
app:
  start: npm start
  url: http://127.0.0.1:3000
  ready_timeout: 5m
`), own)
	is.NoErr(t, err)
	is.Equal(t, &App{Start: "npm start", URL: "http://127.0.0.1:3000", ReadyTimeout: 5 * time.Minute}, c.App)

	c, err = Parse([]byte("app: { start: npm start, url: 'http://[::1]:8080/' }"), own)
	is.NoErr(t, err)
	is.Equal(t, 2*time.Minute, c.App.ReadyTimeout, "ready_timeout defaults to 2m")

	c, err = Parse([]byte("app: { start: npm start, url: 'https://localhost' }"), own)
	is.NoErr(t, err)
	is.Equal(t, "https://localhost", c.App.URL)
}

func TestParseRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"an unknown key":          {"plan: { max_tasks: 10 }", "field plan not found"},
		"a typo":                  {"loop: { max_attemps: 3 }", "max_attemps"},
		"a fraction":              {"loop: { max_attempts: 1.5 }", "not an integer"},
		"no attempts":             {"loop: { max_attempts: 0 }", "loop.max_attempts"},
		"a bad effort":            {"runs: { effort: { build: huge } }", "runs.effort.build"},
		"a bad pattern":           {`usage_limit: { pattern: "(" }`, "usage_limit.pattern"},
		"the daemon's branch":     {"base_branch: issuedog/x", "base_branch"},
		"a URL as a host":         {"network: { allow: ['https://x.io'] }", "network.allow"},
		"two documents":           {"loop: {}\n---\nloop: {}", "more than one"},
		"an empty command":        {"verify: { commands: [''] }", "empty command"},
		"an empty app":            {"app: {}", "app.start"},
		"no app start":            {"app: { url: 'http://127.0.0.1:3000' }", "app.start"},
		"a blank app start":       {"app: { start: ' ', url: 'http://127.0.0.1:3000' }", "app.start"},
		"no app url":              {"app: { start: x }", "app.url"},
		"a remote app url":        {"app: { start: x, url: 'http://example.com:3000' }", "app.url"},
		"a non-HTTP app url":      {"app: { start: x, url: 'ftp://127.0.0.1:3000' }", "app.url"},
		"a bare app url":          {"app: { start: x, url: '127.0.0.1:3000' }", "app.url"},
		"a negative ready":        {"app: { start: x, url: 'http://127.0.0.1:3000', ready_timeout: -1m }", "app.ready_timeout"},
		"an unknown app key":      {"app: { start: x, url: 'http://127.0.0.1:3000', port: 3000 }", "field port not found"},
		"a repo with no slash":    {"repos: [mertenvg]", `repos has "mertenvg", which is not owner/name`},
		"a repo with no owner":    {"repos: [/site]", `repos has "/site", which is not owner/name`},
		"a repo with no name":     {"repos: [mertenvg/]", `repos has "mertenvg/", which is not owner/name`},
		"a repo with two slashes": {"repos: [mertenvg/site/x]", `repos has "mertenvg/site/x", which is not owner/name`},
		"a repo with a space":     {"repos: ['mertenvg/my site']", `repos has "mertenvg/my site", which is not owner/name`},
		"an empty repo":           {"repos: ['']", `repos has "", which is not owner/name`},
		"a repo listed twice":     {"repos: [mertenvg/site, acme/x, MertenVG/Site]", `repos has "MertenVG/Site" twice`},
		"the daemon's own repo":   {"repos: [acme/x, mertenvg/issuedog]", `repos has "mertenvg/issuedog", the daemon's own repo`},
		"its own repo in caps":    {"repos: [MertenVG/IssueDog]", `repos has "MertenVG/IssueDog", the daemon's own repo`},
		"repos as a string":       {"repos: mertenvg/site", "cannot unmarshal"},
	} {
		_, err := Parse([]byte(tc.yaml), own)
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}
