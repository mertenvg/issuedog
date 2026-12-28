// Command issuedog turns GitHub issues into reviewed pull requests.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/appkey"
	"github.com/mertenvg/issuedog/internal/bench"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/egress"
	"github.com/mertenvg/issuedog/internal/firewall"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/hub"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// version is set at build time with -ldflags "-X main.version=...". When it
// is empty, binaryVersion falls back on the version Go recorded.
var version string

// binaryVersion is the binary's own version: built, the -X main.version
// value, when there is one; otherwise the module version Go recorded when it
// built the binary from the module cache, as go install pkg@ref does;
// otherwise "dev". Go 1.24 and later stamp a plain go build in a git checkout
// with a pseudo-version too, but also with vcs.* settings, which a module
// cache build lacks.
func binaryVersion(built string, info *debug.BuildInfo, ok bool) string {
	if built != "" {
		return built
	}
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return "dev"
		}
	}
	return info.Main.Version
}

// imageVersion is the image's version from ISSUEDOG_IMAGE_VERSION, which the
// Dockerfile sets, or "none" when it is unset or empty, as outside a
// container. A repeated name takes its last value, as os/exec does.
func imageVersion(environ []string) string {
	if value := envMap(environ)["ISSUEDOG_IMAGE_VERSION"]; value != "" {
		return value
	}
	return "none"
}

func main() {
	stop := setupLogging(os.Stdout, os.Stderr)
	code := run(os.Args[1:], os.Environ(), os.Stdin, os.Stdout)
	logr.Wait()
	stop()
	os.Exit(code)
}

// setupLogging sends every log message to stdout, and errors and panics to
// stderr as well. The returned func removes both writers.
func setupLogging(stdout, stderr io.Writer) (stop func()) {
	stopOut := logr.AddWriter(stdout, logr.WithFilter(logr.All))
	stopErr := logr.AddWriter(stderr, logr.WithFilter(logr.Critical))
	return func() {
		stopErr()
		stopOut()
	}
}

// run is the whole program. It writes through logr, which main's setupLogging
// sends to stdout and stderr, except for the version and help text, which are
// the program's own output rather than logs and go to stdout as plain text.
// When ISSUEDOG_UPDATE_BIN names an updated binary, run first hands over to
// it (handOver). Every start but those with plain output, the version, help
// and as-agent, whose output is its command's, then logs the binary's path
// and versions first (logStart).
func run(args, environ []string, stdin io.Reader, stdout io.Writer) int {
	// A hand-over passes the image binary's capabilities on through the
	// inheritable and ambient sets, which children inherit, so they go first.
	if err := clearInheritedCaps(); err != nil {
		logr.Errorf("clearing the inherited capabilities: %v", err)
		return 1
	}
	// Before anything else, flags included, so the updated binary reads them.
	if err := handOver(args, environ); err != nil {
		logr.Errorf("handing over to the updated binary that %s names: %v", updateBinVar, err)
		return 1
	}
	readPaths(environ)
	fs := flag.NewFlagSet("issuedog", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // usage goes through logr
	showVersion := fs.Bool("version", false, "print the version and exit")
	shadowRun := fs.Bool("shadow", false, "read the repo and log what the daemon would do, and write nothing")
	only := fs.String("issues", "", "with -shadow: the only issues to look at, as numbers with commas between")
	configBranch := fs.String("config-branch", "", "with -shadow: the branch to read .issuedog/config.yaml from, in place of the default branch")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return printOut(stdout, usage+"\n")
	} else if err != nil {
		logr.Errorf("issuedog: %v\n%s", err, usage)
		return 2
	}
	if *showVersion {
		info, ok := debug.ReadBuildInfo()
		return printOut(stdout, "issuedog "+binaryVersion(version, info, ok)+"\nimage "+imageVersion(environ)+"\n")
	}
	// Commands don't need a Claude credential, so they run before its check.
	if fs.NArg() > 0 {
		return command(fs.Args(), environ, stdin, stdout)
	}
	logStart(environ)
	issues, err := parseIssues(*only)
	if err == nil && len(issues) > 0 && !*shadowRun {
		err = errors.New("-issues needs -shadow")
	}
	if err == nil && *configBranch != "" && !*shadowRun {
		// The daemon itself takes its config from the default branch
		// only: what is merged there was reviewed.
		err = errors.New("-config-branch needs -shadow")
	}
	if err != nil {
		logr.Errorf("issuedog: %v\n%s", err, usage)
		return 2
	}
	cred, err := agent.Credential(environ)
	if err != nil {
		logr.Errorf("checking the Claude credential: %v", err)
		return 1
	}
	set, err := readSettings(environ)
	if err != nil {
		logr.Errorf("reading the settings: %v", err)
		return 1
	}
	// A missing or loose key or worker token stops startup before the
	// firewall. A hub-connected daemon never reads the key.
	var key []byte
	var src *hub.Source
	if url := hubURL(environ); url != "" {
		token, from, err := workerToken(environ)
		if err != nil {
			logr.Errorf("loading the hub's worker token: %v", err)
			return 1
		}
		src = hub.NewSource(url, token, hubTransport)
		logr.Infof("running against the hub at %s, with the worker token from %s", url, from)
	} else {
		keyPath := appkey.DefaultPath(stateDir)
		if key, err = appkey.Load(keyPath); err != nil {
			logr.Errorf("loading the App key: %v", err)
			return 1
		}
		logr.Infof("loaded the App key from %s", keyPath)
	}
	ctx, stop := notifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d, err := startDaemon(ctx, set, key, src, cred, mode{shadow: *shadowRun, issues: issues, configBranch: *configBranch})
	if err != nil && ctx.Err() != nil {
		logr.Infof("stopping on a signal during startup: %v", err)
		return 0
	}
	if err != nil {
		logr.Errorf("starting the daemon: %v", err)
		return 1
	}
	// network.allow is read once, so a change to it takes effect on restart.
	proxy, err := startEgress(d.allow)
	if err != nil {
		logr.Errorf("starting egress: %v", err)
		return 1
	}
	defer func() {
		if err := proxy.Close(); err != nil {
			logr.Errorf("stopping the egress proxy: %v", err)
		}
	}()
	// The relays listen on loopback as this user, which the firewall
	// doesn't filter; a port that can't be bound is a warning, not a stop.
	d.relays.Apply(d.services)
	defer func() {
		if err := d.relays.Close(); err != nil {
			logr.Errorf("stopping the service relays: %v", err)
		}
	}()
	// A worker token the hub refuses, as one revoked, stops both loops.
	if err := d.run(ctx); err != nil {
		logr.Errorf("stopping: %v", err)
		return 1
	}
	logr.Info("stopping on a signal")
	return 0
}

// settings are the daemon's own, from the environment. A hub-connected
// daemon's appID and installationID are zero: it takes the installation
// from the hub.
type settings struct {
	owner, name           string
	appID, installationID int64
}

// readSettings reads ISSUEDOG_REPO (owner/name) from environ and, unless
// ISSUEDOG_HUB_URL is set, ISSUEDOG_APP_ID and ISSUEDOG_INSTALLATION_ID.
// With ISSUEDOG_HUB_URL set, either of those is an error.
func readSettings(environ []string) (settings, error) {
	env := envMap(environ)
	var set settings
	var ok bool
	set.owner, set.name, ok = strings.Cut(env["ISSUEDOG_REPO"], "/")
	if !ok || set.owner == "" || set.name == "" || strings.Contains(set.name, "/") {
		return settings{}, fmt.Errorf("ISSUEDOG_REPO is %q, not owner/name", env["ISSUEDOG_REPO"])
	}
	ids := []struct {
		name string
		to   *int64
	}{{"ISSUEDOG_APP_ID", &set.appID}, {"ISSUEDOG_INSTALLATION_ID", &set.installationID}}
	if hubURL(environ) != "" {
		for _, id := range ids {
			if env[id.name] != "" {
				return settings{}, fmt.Errorf("ISSUEDOG_HUB_URL is set with %s; a hub-connected daemon takes no key settings", id.name)
			}
		}
		return set, nil
	}
	for _, id := range ids {
		n, err := strconv.ParseInt(env[id.name], 10, 64)
		if err != nil || n <= 0 {
			return settings{}, fmt.Errorf("%s is %q, not a positive number", id.name, env[id.name])
		}
		*id.to = n
	}
	return set, nil
}

// hubURL is ISSUEDOG_HUB_URL from environ: the hub a hub-connected daemon
// takes its installation tokens from, or "" for a daemon on the App's key.
func hubURL(environ []string) string {
	return envMap(environ)["ISSUEDOG_HUB_URL"]
}

// workerToken is the hub's worker token: ISSUEDOG_HUB_TOKEN when it is set,
// else the one in hub-token in the state directory, which LoadHubToken
// checks as Load checks the key. It returns where it took the token from,
// for the log.
func workerToken(environ []string) (token, from string, err error) {
	if token := strings.TrimSpace(envMap(environ)["ISSUEDOG_HUB_TOKEN"]); token != "" {
		return token, "ISSUEDOG_HUB_TOKEN", nil
	}
	path := appkey.HubTokenPath(stateDir)
	token, err = appkey.LoadHubToken(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("ISSUEDOG_HUB_TOKEN is unset and there is no %s at %s", appkey.HubTokenName, path)
	}
	if err != nil {
		return "", "", err
	}
	return token, path, nil
}

// readPaths replaces the work, state and run directories, the agent user
// and agent's home with ISSUEDOG_WORK_DIR, ISSUEDOG_STATE_DIR,
// ISSUEDOG_RUN_DIR, ISSUEDOG_AGENT_USER and ISSUEDOG_AGENT_HOME from
// environ, each when it is set and not empty. The image's values stay as
// the defaults.
func readPaths(environ []string) {
	env := envMap(environ)
	for _, p := range []struct {
		name string
		to   *string
	}{
		{"ISSUEDOG_WORK_DIR", &workDir},
		{"ISSUEDOG_STATE_DIR", &stateDir},
		{"ISSUEDOG_RUN_DIR", &runDir},
		{"ISSUEDOG_AGENT_USER", &agentUser},
		{"ISSUEDOG_AGENT_HOME", &agentHome},
	} {
		if v := env[p.name]; v != "" {
			*p.to = v
		}
	}
}

// envMap reads environ's NAME=value entries; a later one wins.
func envMap(environ []string) map[string]string {
	env := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return env
}

// branchRulesBranch is the branch name whose rules the startup check
// reads. It's under issuedog/, so the issuedog branches ruleset's
// issuedog/* pattern covers it, and no leaf's branch uses it, as theirs
// start issuedog/<n>. GitHub matches the pattern against the name,
// so the branch needn't exist.
const branchRulesBranch = "issuedog/ruleset-check"

// branchRulesNeeded are the rules the daemon's branches rely on the
// issuedog branches ruleset for: restrict creations,
// restrict deletions and block force pushes, by their rule types.
var branchRulesNeeded = []string{"creation", "deletion", "non_fast_forward"}

// checkBranchRules checks that the active rules on branchRulesBranch,
// org rulesets' included, have every rule in branchRulesNeeded, and
// returns an error naming each one missing, or the read's error. The App
// can't read a ruleset's bypass list, so the check can't confirm it.
func checkBranchRules(ctx context.Context, client *github.Client, owner, name string) error {
	types, err := client.BranchRuleTypes(ctx, owner, name, branchRulesBranch)
	if err != nil {
		return fmt.Errorf("reading the rules on %s: %w", branchRulesBranch, err)
	}
	var missing []string
	for _, rule := range branchRulesNeeded {
		if !slices.Contains(types, rule) {
			missing = append(missing, rule)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the active rules on %s lack %s, which the daemon's branches rely on",
			branchRulesBranch, strings.Join(missing, ", "))
	}
	return nil
}

// printOut writes the program's own plain output, the version or help, and
// returns the exit code: 0, or 1 if stdout can't take it.
func printOut(stdout io.Writer, text string) int {
	if _, err := io.WriteString(stdout, text); err != nil {
		logr.Errorf("writing to stdout: %v", err)
		return 1
	}
	return 0
}

// parseIssues reads the -issues list.
func parseIssues(list string) ([]int, error) {
	var issues []int
	for _, part := range strings.Split(list, ",") {
		if part = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "#")); part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("-issues has %q, which is no issue number", part)
		}
		issues = append(issues, n)
	}
	return issues, nil
}

const usage = `usage:
  issuedog [-version]
  issuedog -shadow [-issues 12,15] [-config-branch name]
                                      log what the daemon would do; write nothing
  issuedog key import [-path file] < app-key.pem
  issuedog key check [-path file]     the file defaults to ` + appkey.DefaultName + ` in the state directory
  issuedog hub import [-path file] < worker-token
                                      the file defaults to ` + appkey.HubTokenName + ` in the state directory`

// command runs "key import" (store the App key from stdin), "key check" or
// "hub import" (store the hub's worker token from stdin).
// The unlisted "egress" serves the firewall and proxy, the unlisted
// "as-agent" runs one command as agent, and the unlisted "handoff" hands a
// checkout's commits to a bare repo, all for sandbox/test.sh.
func command(args, environ []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 1 && args[0] == "egress" {
		logStart(environ)
		return serveEgress()
	}
	if len(args) > 0 && args[0] == "as-agent" {
		return runAsAgent(args[1:], stdin, stdout)
	}
	if len(args) > 0 && args[0] == "handoff" {
		return runHandoff(args[1:], environ)
	}
	keyCommand := len(args) >= 2 && args[0] == "key" && (args[1] == "import" || args[1] == "check")
	hubCommand := len(args) >= 2 && args[0] == "hub" && args[1] == "import"
	if !keyCommand && !hubCommand {
		logr.Error(usage)
		return 2
	}
	fs := flag.NewFlagSet("issuedog "+args[0]+" "+args[1], flag.ContinueOnError)
	fs.SetOutput(io.Discard) // usage goes through logr
	var path *string
	if hubCommand {
		path = fs.String("path", appkey.HubTokenPath(stateDir), "the worker token's file")
	} else {
		path = fs.String("path", appkey.DefaultPath(stateDir), "the key file")
	}
	err := fs.Parse(args[2:])
	if errors.Is(err, flag.ErrHelp) {
		return printOut(stdout, usage+"\n")
	}
	if err == nil && fs.NArg() > 0 {
		err = fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if err != nil {
		logr.Errorf("issuedog %s %s: %v\n%s", args[0], args[1], err, usage)
		return 2
	}
	logStart(environ)
	if hubCommand {
		if err := appkey.ImportHubToken(*path, stdin); err != nil {
			logr.Errorf("importing the hub's worker token: %v", err)
			return 1
		}
		logr.Infof("imported the hub's worker token to %s", *path)
		return 0
	}
	if args[1] == "import" {
		if err := appkey.Import(*path, stdin); err != nil {
			logr.Errorf("importing the App key: %v", err)
			return 1
		}
		logr.Infof("imported the App key to %s", *path)
		return 0
	}
	if _, err := appkey.Load(*path); err != nil {
		logr.Errorf("checking the App key: %v", err)
		return 1
	}
	logr.Infof("the App key at %s is usable", *path)
	return 0
}

// The port on 127.0.0.1 where the egress proxy listens. The firewall lets
// agent connect to that port and nothing else, so stage runs pass
// http://127.0.0.1:3128 to agent.Env as the proxy.
const proxyPort = 3128

// The daemon's directories, the agent user and agent's home, which readPaths
// replaces from the environment; these are the image's values.
// Tests replace them.
var (
	workDir   = "/work"
	stateDir  = "/state"        // the App key or the hub's worker token, the lease and run results
	runDir    = "/run/issuedog" // each run's context files
	agentUser = "agent"
	agentHome = "/home/agent"
)

// The startup steps that need privileges or a fixed port, where GitHub, the
// clone and the hub are, and how signals stop the daemon. Tests replace them.
var (
	applyFirewall = firewall.Apply
	listenProxy   = egress.Listen
	apiURL        = "" // api.github.com
	gitRemote     = func(owner, name string) string { return "https://github.com/" + owner + "/" + name + ".git" }
	claudePath    = "claude"
	notifyContext = signal.NotifyContext
	hubTransport  http.RoundTripper // nil: http.DefaultTransport
)

// startEgress applies the agent firewall, then serves the egress proxy,
// which allows the hosts in allow (network.allow), until the
// returned server is closed.
func startEgress(allow []string) (*http.Server, error) {
	if err := applyFirewall(agentUser); err != nil {
		return nil, fmt.Errorf("applying the agent firewall: %w", err)
	}
	l, err := listenProxy(proxyPort)
	if err != nil {
		return nil, fmt.Errorf("listening for the egress proxy: %w", err)
	}
	// Tunnels are hijacked, so the header timeout only limits the request.
	srv := &http.Server{Handler: egress.New(allow), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logr.Errorf("serving the egress proxy: %v", err)
		}
	}()
	logr.Infof("egress proxy listening on http://%s, allowing %s", l.Addr(), strings.Join(allow, ", "))
	return srv, nil
}

// serveEgress runs startEgress, with the default network.allow, until SIGINT
// or SIGTERM. It lets sandbox/test.sh check egress without GitHub.
func serveEgress() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	proxy, err := startEgress(config.Defaults().Network.Allow)
	if err != nil {
		logr.Errorf("starting egress: %v", err)
		return 1
	}
	<-ctx.Done()
	if err := proxy.Close(); err != nil {
		logr.Errorf("stopping the egress proxy: %v", err)
		return 1
	}
	return 0
}

// agentCredential looks up agent's uid and gid. Tests replace it.
var agentCredential = agent.UserCredential

// agentEnv is the whole environment of an as-agent command.
func agentEnv() []string {
	return []string{"HOME=" + agentHome, "PATH=/usr/local/bin:/usr/bin:/bin"}
}

const asAgentUsage = "usage: issuedog as-agent -- <command> [args...]"

// runAsAgent runs "as-agent -- <command> [args...]": one command as agent,
// through the uid switch stage runs use, so sandbox/test.sh can check what an
// agent process gets. The command's stdout is this program's output, and its
// stderr is logged. It exits with the command's exit code.
func runAsAgent(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) < 2 || args[0] != "--" {
		logr.Error(asAgentUsage)
		return 2
	}
	cred, err := agentCredential(agentUser)
	if err != nil {
		logr.Errorf("running %s as %s: %v", args[1], agentUser, err)
		return 1
	}
	var stderr bytes.Buffer
	cmd := exec.Command(args[1], args[2:]...)
	cmd.Dir = "/"
	cmd.Env = agentEnv()
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = agent.SysProcAttr(cred)
	err = cmd.Run()
	if stderr.Len() > 0 {
		logr.Warnf("%s as %s wrote to stderr: %s", args[1], agentUser, bytes.TrimSpace(stderr.Bytes()))
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.Exited() {
		return exitErr.ExitCode()
	}
	if err != nil {
		logr.Errorf("running %s as %s: %v", args[1], agentUser, err)
		return 1
	}
	return 0
}

const handoffUsage = "usage: issuedog handoff <clone> <start-sha> <bare-repo> <run-id>   (absolute paths)"

// runHandoff runs "handoff <clone> <start-sha> <bare-repo> <run-id>": the
// daemon's own handoff of a run's commits, so sandbox/test.sh can
// check it between the two uids. It exits 0 once the commits are in the bare
// repo, or when the clone has none past start. It rewrites the shared
// .agent.gitconfig in the run directory, naming bare as agent's
// safe.directory, so it's for the sandbox only, never beside a running
// daemon.
func runHandoff(args, environ []string) int {
	if len(args) != 4 || !filepath.IsAbs(args[0]) || !filepath.IsAbs(args[2]) {
		logr.Error(handoffUsage)
		return 2
	}
	logStart(environ)
	clone, start, bare, runID := filepath.Clean(args[0]), args[1], args[2], args[3]
	if err := handoff(context.Background(), clone, start, bare, runID); err != nil {
		logr.Errorf("handing off run %s from %s: %v", runID, clone, err)
		return 1
	}
	return 0
}

// handoff bundles start..HEAD in clone as agent, with workspace.Bundle and
// the uid switch stage runs use, onto a file in a dir only this process's
// uid can write. Then repo.FetchBundle fetches that file into bare, as this
// process, under repo.RunsRef+runID, and the head is logged. A clone with no
// commits past start gives no bundle, and nothing is fetched. The bundle and
// fetch are the daemon's own, bench.BundleAndFetch, and agent's git runs
// with the global config a stage run's Prepare writes, so the sandbox checks
// the path a stage run takes.
func handoff(ctx context.Context, clone, start, bare, runID string) (err error) {
	cred, err := agentCredential(agentUser)
	if err != nil {
		return fmt.Errorf("looking up %s: %w", agentUser, err)
	}
	// MkdirTemp makes the dir 0700, so only this uid can write in it.
	dir, err := os.MkdirTemp("", "issuedog-handoff-")
	if err != nil {
		return fmt.Errorf("making the bundle's dir: %w", err)
	}
	defer func() {
		if rerr := os.RemoveAll(dir); rerr != nil {
			err = errors.Join(err, fmt.Errorf("removing the bundle's dir: %w", rerr))
		}
	}()
	// The clone is the run in its parent dir named by its base, as a stage
	// run's clone is RunsDir/<run-id>. The context dir is the daemon's, as
	// for stage runs: agent can't write it, so it can't plant a git config
	// there.
	w := &workspace.Workspace{Bare: bare, RunsDir: filepath.Dir(clone), ContextDir: runDir, Credential: cred}
	if err := w.WriteGitConfig(); err != nil {
		return fmt.Errorf("writing %s's git config: %w", agentUser, err)
	}
	head, err := bench.BundleAndFetch(ctx, w, repo.New("", bare), filepath.Base(clone), runID, start, filepath.Join(dir, "run.bundle"))
	if err != nil {
		return fmt.Errorf("bundling as %s and fetching into %s: %w", agentUser, bare, err)
	}
	if head == "" {
		logr.Infof("run %s has no commits past %s in %s, so there's no bundle to fetch", runID, start, clone)
		return nil
	}
	logr.Infof("fetched run %s's bundle into %s: %s%s is %s", runID, bare, repo.RunsRef, runID, head)
	return nil
}
