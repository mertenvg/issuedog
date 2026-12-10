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
	} {
		_, err := Parse([]byte(tc.yaml))
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}
