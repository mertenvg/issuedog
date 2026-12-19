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
	is.Len(t, 0, c.Network.Services, "no services key relays nothing")
	is.Len(t, 0, c.Network.Relays())
	is.True(t, c.App == nil, "no app section leaves the app settings empty")
	is.Len(t, 0, c.Repos, "no repos key lists no repos")
	is.True(t, !c.TagsSemver(), "no tags key tags nothing")

	c, err = Parse([]byte("repos: [mertenvg/site, acme/widgets.go]"), own)
	is.NoErr(t, err)
	is.Equal(t, []string{"mertenvg/site", "acme/widgets.go"}, c.Repos)

	c, err = Parse([]byte("tags: semver"), own)
	is.NoErr(t, err)
	is.True(t, c.TagsSemver(), "tags: semver turns tagging on")
}

func TestParseServices(t *testing.T) {
	c, err := Parse([]byte("network: {services: [db:5432]}"), own)
	is.NoErr(t, err)
	is.Equal(t, []string{"db:5432"}, c.Network.Services)
	is.Equal(t, []Service{{Host: "db", Port: 5432}}, c.Network.Relays())
	is.Equal(t, []string{"api.anthropic.com"}, c.Network.Allow, "services leaves allow at its default")

	c, err = Parse([]byte("network: {services: [db:5432, cache.internal:6379, 10.0.0.7:1, mail:65535]}"), own)
	is.NoErr(t, err)
	is.Equal(t, []Service{{"db", 5432}, {"cache.internal", 6379}, {"10.0.0.7", 1}, {"mail", 65535}}, c.Network.Relays(), "each entry in order")
	is.Equal(t, "cache.internal:6379", c.Network.Relays()[1].String())

	c, err = Parse([]byte("network: {services: []}"), own)
	is.NoErr(t, err)
	is.Len(t, 0, c.Network.Relays(), "an empty list relays nothing")
}

func TestParseRefusesServices(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"no port":           {"network: {services: [db]}", `network.services has "db", which is not host:port`},
		"no host":           {"network: {services: [':5432']}", `network.services has ":5432", whose host is no host name`},
		"a host with space": {"network: {services: ['my db:5432']}", `network.services has "my db:5432", whose host`},
		"a host with tab":   {"network: {services: [\"my\\tdb:5432\"]}", `network.services has "my\tdb:5432", whose host`},
		"a URL":             {"network: {services: ['tcp://db:5432']}", `network.services has "tcp://db:5432", whose host`},
		"a host with slash": {"network: {services: ['db/x:5432']}", `network.services has "db/x:5432", whose host`},
		"a host with colon": {"network: {services: ['db:x:5432']}", `network.services has "db:x:5432", whose host`},
		"an IPv6 address":   {"network: {services: ['[::1]:5432']}", `network.services has "[::1]:5432", whose host`},
		"an empty port":     {"network: {services: ['db:']}", `network.services has "db:", whose port is not in 1–65535`},
		"a port of 0":       {"network: {services: ['db:0']}", `network.services has "db:0", whose port`},
		"a port too big":    {"network: {services: ['db:65536']}", `network.services has "db:65536", whose port`},
		"a negative port":   {"network: {services: ['db:-1']}", `network.services has "db:-1", whose port`},
		"a signed port":     {"network: {services: ['db:+5432']}", `network.services has "db:+5432", whose port`},
		"a named port":      {"network: {services: ['db:postgres']}", `network.services has "db:postgres", whose port`},
		"an empty entry":    {"network: {services: ['']}", `network.services has "", which is not host:port`},
		"one port twice":    {"network: {services: [db:5432, cache:6379, other:5432]}", `network.services has "db:5432" and "other:5432", both on port 5432`},
		"one entry twice":   {"network: {services: [db:5432, db:5432]}", `network.services has "db:5432" and "db:5432", both on port 5432`},
		"services a string": {"network: {services: db:5432}", "cannot unmarshal"},
	} {
		_, err := Parse([]byte(tc.yaml), own)
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}

func TestParseImage(t *testing.T) {
	c, err := Parse(nil, own)
	is.NoErr(t, err)
	is.Equal(t, Image{}, c.Image, "no image section names no tools")

	c, err = Parse([]byte(`
image:
  apt_packages: [postgresql-client, protobuf-compiler=3.21.12-11]
  go_tools: [google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6, golang.org/x/tools/cmd/stringer@latest]
`), own)
	is.NoErr(t, err)
	is.Equal(t, []string{"postgresql-client", "protobuf-compiler=3.21.12-11"}, c.Image.AptPackages)
	is.Equal(t, []string{"google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6", "golang.org/x/tools/cmd/stringer@latest"}, c.Image.GoTools)

	c, err = Parse([]byte("image: { apt_packages: [jq] }"), own)
	is.NoErr(t, err)
	is.Equal(t, Image{AptPackages: []string{"jq"}}, c.Image, "one list without the other")

	c, err = Parse([]byte("image: { go_tools: [] }"), own)
	is.NoErr(t, err)
	is.Len(t, 0, c.Image.GoTools, "an empty list names nothing")
}

func TestParseRefusesImage(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"an empty package":       {"image: { apt_packages: [jq, ''] }", `image.apt_packages has "", which is empty or holds whitespace`},
		"a package with a space": {"image: { apt_packages: ['jq curl'] }", `image.apt_packages has "jq curl", which is empty or holds whitespace`},
		"a package with a tab":   {"image: { apt_packages: [\"jq\\t\"] }", `image.apt_packages has "jq\t", which is empty`},
		"an empty tool":          {"image: { go_tools: [''] }", `image.go_tools has "", which is empty or holds whitespace`},
		"a tool with a space":    {"image: { go_tools: ['x.io/a @v1'] }", `image.go_tools has "x.io/a @v1", which is empty or holds whitespace`},
		"a tool with no version": {"image: { go_tools: [x.io/a@v1, x.io/b] }", `image.go_tools has "x.io/b", which is not module@version`},
		"a tool with an empty @": {"image: { go_tools: ['x.io/a@'] }", `image.go_tools has "x.io/a@", which is not module@version`},
		"a tool with no module":  {"image: { go_tools: ['@v1'] }", `image.go_tools has "@v1", which is not module@version`},
		"a tool with two @":      {"image: { go_tools: ['x.io/a@v1@v2'] }", `image.go_tools has "x.io/a@v1@v2", which is not module@version`},
		"an unknown key":         {"image: { npm_packages: [x] }", "field npm_packages not found"},
		"packages as a string":   {"image: { apt_packages: jq }", "cannot unmarshal"},
		"image as a list":        {"image: [jq]", "cannot unmarshal"},
	} {
		_, err := Parse([]byte(tc.yaml), own)
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}

func TestValidateImageLists(t *testing.T) {
	is.NoErr(t, ValidateAptPackages("IMAGE_APT_PACKAGES", nil))
	is.NoErr(t, ValidateGoTools("IMAGE_GO_TOOLS", []string{"x.io/a@v1"}))
	is.Err(t, ValidateAptPackages("IMAGE_APT_PACKAGES", []string{"jq", ""}), `IMAGE_APT_PACKAGES has "", which is empty or holds whitespace`)
	is.Err(t, ValidateGoTools("IMAGE_GO_TOOLS", []string{"x.io/a"}), `IMAGE_GO_TOOLS has "x.io/a", which is not module@version`)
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
		"an unknown tags":         {"tags: foo", `tags is "foo", not semver`},
		"tags in caps":            {"tags: Semver", `tags is "Semver", not semver`},
		"tags as a list":          {"tags: [semver]", "cannot unmarshal"},
	} {
		_, err := Parse([]byte(tc.yaml), own)
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}

func TestParseAttention(t *testing.T) {
	c, err := Parse(nil, own)
	is.NoErr(t, err)
	is.Equal(t, []AttentionRule{{Why: "the daemon's own config changes", Paths: []string{".issuedog/config.yaml"}}}, c.Attention, "the default names the config")

	c, err = Parse([]byte("attention: []"), own)
	is.NoErr(t, err)
	is.Len(t, 0, c.Attention, "an empty list turns attention off")

	c, err = Parse([]byte(`
attention:
  - why: the merge rules live here
    paths: [/internal/mergequeue/, "*.sql"]
  - why: the docs are the spec
    paths: [docs/]
`), own)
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
		_, err := Parse([]byte(tc.yaml), own)
		t.Log(name)
		is.Err(t, err, tc.want)
	}
}

func TestAttend(t *testing.T) {
	c, err := Parse(nil, own)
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
`), own)
	is.NoErr(t, err)
	got, err = c.Attend([]string{"main.go", "internal/config/config.go", "docs/config.md", "a/docs/x.go", "README.md", "x/internal/config/y.go"})
	is.NoErr(t, err)
	is.Equal(t, []Attended{
		{Path: "internal/config/config.go", Why: []string{"config"}},
		{Path: "docs/config.md", Why: []string{"docs are the spec", "markdown"}},
		{Path: "a/docs/x.go", Why: []string{"docs are the spec"}},
		{Path: "README.md", Why: []string{"docs are the spec", "markdown"}},
	}, got, "each matched path in order, with each why once")

	c, err = Parse([]byte("attention: []"), own)
	is.NoErr(t, err)
	got, err = c.Attend([]string{".issuedog/config.yaml"})
	is.NoErr(t, err)
	is.Len(t, 0, got, "no rules match nothing")
}
