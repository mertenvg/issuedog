// Package config is .issuedog/config.yaml (docs/config.md).
package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Path is where the config is in the target repo.
const Path = ".issuedog/config.yaml"

// DefaultUsageLimit is the default of usage_limit.pattern.
const DefaultUsageLimit = `(?i)((usage|session|weekly|opus|sonnet|fable) limit|you('|’)?ve (hit|reached) your [a-z ]*limit|you have (hit|reached) your [a-z ]*limit)`

// The kinds of run (docs/config.md).
const (
	Converse = "converse"
	Build    = "build"
	Verify   = "verify"
)

// Config is the whole file.
type Config struct {
	// BaseBranch is where pull requests go; "" means the repo's default
	// branch.
	BaseBranch string     `yaml:"base_branch"`
	Verify     VerifyConf `yaml:"verify"`
	Runs       Runs       `yaml:"runs"`
	Loop       Loop       `yaml:"loop"`
	Network    Network    `yaml:"network"`
	UsageLimit UsageLimit `yaml:"usage_limit"`
	// App is how to start the repo's app and where it listens; nil when the
	// repo has no app section.
	App *App `yaml:"app"`
	// Repos is the repos, as owner/name, a plan may file into; nil when
	// the file has no repos key.
	Repos []string `yaml:"repos"`
}

type VerifyConf struct {
	Commands       []string      `yaml:"commands"`
	CommandTimeout time.Duration `yaml:"command_timeout"`
}

// PerRun holds one value for each kind of run.
type PerRun[T any] struct {
	Converse T `yaml:"converse"`
	Build    T `yaml:"build"`
	Verify   T `yaml:"verify"`
}

// Of is the value for a kind of run.
func (p PerRun[T]) Of(kind string) T {
	switch kind {
	case Build:
		return p.Build
	case Verify:
		return p.Verify
	}
	return p.Converse
}

type Runs struct {
	Model    PerRun[string]        `yaml:"model"`
	Effort   PerRun[string]        `yaml:"effort"`
	Timeouts PerRun[time.Duration] `yaml:"timeouts"`
	MaxTurns PerRun[Int]           `yaml:"max_turns"`
}

type Loop struct {
	IdleSleep   time.Duration `yaml:"idle_sleep"`
	MaxAttempts Int           `yaml:"max_attempts"`
}

type Network struct {
	Allow []string `yaml:"allow"`
}

type UsageLimit struct {
	Pattern string `yaml:"pattern"`
}

// DefaultReadyTimeout is the default of app.ready_timeout.
const DefaultReadyTimeout = 2 * time.Minute

type App struct {
	Start        string        `yaml:"start"`
	URL          string        `yaml:"url"`
	ReadyTimeout time.Duration `yaml:"ready_timeout"`
}

// loopback is the hosts app.url may name.
var loopback = []string{"127.0.0.1", "localhost", "::1"}

// Int is an int that must be written as one, since yaml.v3 truncates 1.5 to 1.
type Int int

// UnmarshalYAML refuses any node not tagged !!int.
func (i *Int) UnmarshalYAML(n *yaml.Node) error {
	if n.Tag != "!!int" {
		return fmt.Errorf("line %d: %s %q is not an integer", n.Line, n.ShortTag(), n.Value)
	}
	var v int
	if err := n.Decode(&v); err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*i = Int(v)
	return nil
}

// Defaults returns the defaults of docs/config.md.
func Defaults() *Config {
	return &Config{
		Verify: VerifyConf{CommandTimeout: 20 * time.Minute},
		Runs: Runs{
			Timeouts: PerRun[time.Duration]{Converse: 20 * time.Minute, Build: 60 * time.Minute, Verify: 30 * time.Minute},
			MaxTurns: PerRun[Int]{Converse: 60, Build: 200, Verify: 80},
		},
		Loop:       Loop{IdleSleep: time.Minute, MaxAttempts: 5},
		Network:    Network{Allow: []string{"api.anthropic.com"}},
		UsageLimit: UsageLimit{Pattern: DefaultUsageLimit},
	}
}

// Reader reads a file of the target repo. *repo.Repo satisfies it.
type Reader interface {
	ReadFile(ctx context.Context, path string) ([]byte, error)
}

// Load reads and parses the config. own is the daemon's own repo, as
// owner/name.
func Load(ctx context.Context, r Reader, own string) (*Config, error) {
	data, err := r.ReadFile(ctx, Path)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	c, err := Parse(data, own)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return c, nil
}

// Parse decodes data over the defaults and validates the result. An unknown
// key or a value of the wrong type is an error naming it. A key that is set
// replaces its default; a list is replaced, not appended to. own is the
// daemon's own repo, as owner/name, which repos may not list.
func Parse(data []byte, own string) (*Config, error) {
	c := Defaults()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", Path, err)
	}
	switch err := dec.Decode(&yaml.Node{}); {
	case err == nil:
		return nil, fmt.Errorf("parse %s: more than one YAML document", Path)
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("parse %s: %w", Path, err)
	}
	if c.App != nil && c.App.ReadyTimeout == 0 {
		c.App.ReadyTimeout = DefaultReadyTimeout
	}
	if err := c.validate(own); err != nil {
		return nil, fmt.Errorf("validate %s: %w", Path, err)
	}
	return c, nil
}

var efforts = []string{"", "low", "medium", "high", "xhigh", "max"}

func (c *Config) validate(own string) error {
	if strings.ContainsAny(c.BaseBranch, " \t\n~^:?*[\\") || strings.HasPrefix(c.BaseBranch, "-") {
		return fmt.Errorf("base_branch %q is no branch name", c.BaseBranch)
	}
	if strings.HasPrefix(c.BaseBranch, "issuedog/") {
		return fmt.Errorf("base_branch %q is one of the daemon's own branches", c.BaseBranch)
	}
	for _, cmd := range c.Verify.Commands {
		if strings.TrimSpace(cmd) == "" {
			return errors.New("verify.commands has an empty command")
		}
	}
	if _, err := regexp.Compile(c.UsageLimit.Pattern); err != nil || c.UsageLimit.Pattern == "" {
		return fmt.Errorf("usage_limit.pattern %q is no pattern: %w", c.UsageLimit.Pattern, err)
	}
	for _, kind := range []string{Converse, Build, Verify} {
		if e := c.Runs.Effort.Of(kind); !slices.Contains(efforts, e) {
			return fmt.Errorf("runs.effort.%s is %q, not one of %s", kind, e, strings.Join(efforts[1:], ", "))
		}
		if c.Runs.Timeouts.Of(kind) <= 0 {
			return fmt.Errorf("runs.timeouts.%s must be more than 0", kind)
		}
		if c.Runs.MaxTurns.Of(kind) <= 0 {
			return fmt.Errorf("runs.max_turns.%s must be more than 0", kind)
		}
	}
	for _, p := range []struct {
		name string
		v    int64
	}{{"verify.command_timeout", int64(c.Verify.CommandTimeout)}, {"loop.idle_sleep", int64(c.Loop.IdleSleep)}, {"loop.max_attempts", int64(c.Loop.MaxAttempts)}} {
		if p.v <= 0 {
			return fmt.Errorf("%s must be more than 0", p.name)
		}
	}
	for _, h := range c.Network.Allow {
		if h == "" || strings.ContainsAny(h, " /:") {
			return fmt.Errorf("network.allow has %q, which is no host name", h)
		}
	}
	if err := validateRepos(c.Repos, own); err != nil {
		return err
	}
	if c.App != nil {
		return c.App.validate()
	}
	return nil
}

// validateRepos refuses an entry that isn't exactly owner/name, one listed
// twice, and own. GitHub's repo names ignore case, so the checks do too.
func validateRepos(repos []string, own string) error {
	seen := map[string]bool{}
	for _, r := range repos {
		owner, name, ok := strings.Cut(r, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") || strings.ContainsFunc(r, unicode.IsSpace) {
			return fmt.Errorf("repos has %q, which is not owner/name", r)
		}
		key := strings.ToLower(r)
		if seen[key] {
			return fmt.Errorf("repos has %q twice", r)
		}
		seen[key] = true
		if strings.EqualFold(r, own) {
			return fmt.Errorf("repos has %q, the daemon's own repo", r)
		}
	}
	return nil
}

func (a *App) validate() error {
	if strings.TrimSpace(a.Start) == "" {
		return errors.New("app.start is missing")
	}
	if a.URL == "" {
		return errors.New("app.url is missing")
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return fmt.Errorf("app.url %q is no URL: %w", a.URL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("app.url %q is no HTTP URL", a.URL)
	}
	if !slices.Contains(loopback, u.Hostname()) {
		return fmt.Errorf("app.url %q is not on %s", a.URL, strings.Join(loopback, ", "))
	}
	if a.ReadyTimeout <= 0 {
		return errors.New("app.ready_timeout must be more than 0")
	}
	return nil
}
