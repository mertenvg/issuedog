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
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hmarr/codeowners"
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

// TagsSemver is the one value of tags: tag the base branch with a semantic
// version when a root completes (docs/config.md).
const TagsSemver = "semver"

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
	// Attention is the rules that name the paths whose changes deserve a
	// closer look.
	Attention []AttentionRule `yaml:"attention"`
	// Repos is the repos, as owner/name, a plan may file into; nil when
	// the file has no repos key.
	Repos []string `yaml:"repos"`
	// Tags is how the daemon tags the base branch when a root completes:
	// TagsSemver, or "" for never.
	Tags string `yaml:"tags"`
	// Image is the extra tools the image build installs; the daemon acts
	// on none of it.
	Image Image `yaml:"image"`
}

// TagsSemver reports whether the daemon tags the base branch with a semantic
// version when a root completes.
func (c *Config) TagsSemver() bool {
	return c.Tags == TagsSemver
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
	// Services is the services the daemon relays from its loopback, each
	// as host:port; Relays parses them.
	Services []string `yaml:"services"`
}

// Service is one entry of network.services: a host on the daemon's network,
// and the port that the daemon relays from 127.0.0.1 to the same port there.
type Service struct {
	Host string
	Port int
}

// String is the entry as the config writes it, host:port.
func (s Service) String() string {
	return s.Host + ":" + strconv.Itoa(s.Port)
}

// Relays is network.services parsed, in its order. A validated config's
// entries all parse.
func (n Network) Relays() []Service {
	out := make([]Service, 0, len(n.Services))
	for _, e := range n.Services {
		if s, err := parseService(e); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// parseService splits an entry of network.services on its last colon into
// a host, not empty and with no space, slash or colon, and a port in
// 1–65535 written in digits only.
func parseService(entry string) (Service, error) {
	i := strings.LastIndex(entry, ":")
	if i < 0 {
		return Service{}, fmt.Errorf("network.services has %q, which is not host:port", entry)
	}
	host, port := entry[:i], entry[i+1:]
	if host == "" || strings.ContainsAny(host, "/:") || strings.ContainsFunc(host, unicode.IsSpace) {
		return Service{}, fmt.Errorf("network.services has %q, whose host is no host name", entry)
	}
	n, err := strconv.Atoi(port)
	if err != nil || strings.Trim(port, "0123456789") != "" || n < 1 || n > 65535 {
		return Service{}, fmt.Errorf("network.services has %q, whose port is not in 1–65535", entry)
	}
	return Service{Host: host, Port: n}, nil
}

// validateServices refuses an entry parseService refuses, and two entries
// with one port, since each port is one listener.
func validateServices(entries []string) error {
	seen := map[int]string{}
	for _, e := range entries {
		s, err := parseService(e)
		if err != nil {
			return err
		}
		if other, ok := seen[s.Port]; ok {
			return fmt.Errorf("network.services has %q and %q, both on port %d", other, e, s.Port)
		}
		seen[s.Port] = e
	}
	return nil
}

// Image is the extra tools the repo's verify commands and runs need, which
// the image build installs (docs/running.md, Extra tools in the image).
type Image struct {
	// AptPackages is Debian packages, each a name with an optional
	// =version.
	AptPackages []string `yaml:"apt_packages"`
	// GoTools is Go tools, each as module@version.
	GoTools []string `yaml:"go_tools"`
}

// Validate refuses an entry ValidateAptPackages or ValidateGoTools refuses,
// naming its list as image.apt_packages or image.go_tools.
func (i Image) Validate() error {
	if err := ValidateAptPackages("image.apt_packages", i.AptPackages); err != nil {
		return err
	}
	return ValidateGoTools("image.go_tools", i.GoTools)
}

// ValidateAptPackages refuses an entry that is empty or holds whitespace.
// list names the list in the error.
func ValidateAptPackages(list string, entries []string) error {
	for _, e := range entries {
		if err := validateEntry(list, e); err != nil {
			return err
		}
	}
	return nil
}

// ValidateGoTools refuses an entry that is empty or holds whitespace, and one
// that isn't module@version with both sides non-empty. list names the list
// in the error.
func ValidateGoTools(list string, entries []string) error {
	for _, e := range entries {
		if err := validateEntry(list, e); err != nil {
			return err
		}
		module, version, ok := strings.Cut(e, "@")
		if !ok || module == "" || version == "" || strings.Contains(version, "@") {
			return fmt.Errorf("%s has %q, which is not module@version", list, e)
		}
	}
	return nil
}

func validateEntry(list, e string) error {
	if e == "" || strings.ContainsFunc(e, unicode.IsSpace) {
		return fmt.Errorf("%s has %q, which is empty or holds whitespace", list, e)
	}
	return nil
}

type UsageLimit struct {
	Pattern string `yaml:"pattern"`
}

// AttentionRule names, in CODEOWNERS patterns, the paths whose changes deserve
// a closer look, and says in one line why.
type AttentionRule struct {
	Why   string   `yaml:"why"`
	Paths []string `yaml:"paths"`
}

// DefaultAttentionWhy is the why of the default attention rule, which names
// the config itself.
const DefaultAttentionWhy = "the daemon's own config changes"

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
		Attention:  []AttentionRule{{Why: DefaultAttentionWhy, Paths: []string{Path}}},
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
	if err := validateServices(c.Network.Services); err != nil {
		return err
	}
	for i, r := range c.Attention {
		if err := r.validate(); err != nil {
			return fmt.Errorf("attention[%d]: %w", i, err)
		}
	}
	if err := validateRepos(c.Repos, own); err != nil {
		return err
	}
	if c.Tags != "" && c.Tags != TagsSemver {
		return fmt.Errorf("tags is %q, not %s", c.Tags, TagsSemver)
	}
	if err := c.Image.Validate(); err != nil {
		return err
	}
	if c.App != nil {
		return c.App.validate()
	}
	return nil
}

func (r AttentionRule) validate() error {
	switch {
	case strings.TrimSpace(r.Why) == "":
		return errors.New("why is missing")
	case strings.ContainsAny(r.Why, "\r\n"):
		return errors.New("why has more than one line")
	case len(r.Paths) == 0:
		return errors.New("paths is missing")
	}
	for _, p := range r.Paths {
		if _, err := pattern(p); err != nil {
			return err
		}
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

// pattern parses p as the pattern of a CODEOWNERS line without owners.
func pattern(p string) (codeowners.Rule, error) {
	if strings.TrimSpace(p) == "" {
		return codeowners.Rule{}, errors.New("paths has an empty pattern")
	}
	rules, err := codeowners.ParseFile(strings.NewReader(p))
	if err == nil && (len(rules) != 1 || len(rules[0].Owners) > 0 || rules[0].RawPattern() != p) {
		err = errors.New("not one pattern")
	}
	if err != nil {
		return codeowners.Rule{}, fmt.Errorf("paths has %q, which is no CODEOWNERS pattern: %w", p, err)
	}
	return rules[0], nil
}

// Attended is a changed file that attention rules match, with the why of
// each rule that matched it.
type Attended struct {
	Path string
	Why  []string
}

// Attend matches changed file paths against the attention rules, each
// pattern as CODEOWNERS matches it. It returns, in the order of paths, one
// entry for each path that a rule matched, with the why of every rule that
// matched it, each why once.
func (c *Config) Attend(paths []string) ([]Attended, error) {
	patterns := make([][]codeowners.Rule, len(c.Attention))
	for i, r := range c.Attention {
		for _, p := range r.Paths {
			pat, err := pattern(p)
			if err != nil {
				return nil, fmt.Errorf("attention[%d]: %w", i, err)
			}
			patterns[i] = append(patterns[i], pat)
		}
	}
	var out []Attended
	for _, path := range paths {
		var why []string
		for i, r := range c.Attention {
			if slices.Contains(why, r.Why) {
				continue
			}
			for _, pat := range patterns[i] {
				ok, err := pat.Match(path)
				if err != nil {
					return nil, fmt.Errorf("match %q against attention[%d]: %w", path, i, err)
				}
				if ok {
					why = append(why, r.Why)
					break
				}
			}
		}
		if len(why) > 0 {
			out = append(out, Attended{Path: path, Why: why})
		}
	}
	return out, nil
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
