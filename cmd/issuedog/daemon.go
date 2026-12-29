package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/bench"
	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/converse"
	"github.com/mertenvg/issuedog/internal/forge"
	"github.com/mertenvg/issuedog/internal/forge/ghforge"
	"github.com/mertenvg/issuedog/internal/forge/shadow"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/hub"
	"github.com/mertenvg/issuedog/internal/mergequeue"
	"github.com/mertenvg/issuedog/internal/nodelock"
	"github.com/mertenvg/issuedog/internal/relay"
	"github.com/mertenvg/issuedog/internal/release"
	"github.com/mertenvg/issuedog/internal/repo"
	"github.com/mertenvg/issuedog/internal/verify"
	"github.com/mertenvg/issuedog/internal/work"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// daemon is the running program: the conversation loop with the merge
// queue, and the work loop, each in its own goroutine, sharing the per-node
// locks (docs/README.md).
type daemon struct {
	// own is the daemon's own repo, as owner/name.
	own           string
	clone         *repo.Repo
	defaultBranch string
	// configBranch is the branch the config is read from: the default
	// branch, except in a shadow run that names another.
	configBranch string
	access       authority.GitHub
	// allow is network.allow as of startup.
	allow []string
	// services is network.services as of startup, which main applies to
	// relays once the firewall is up; each pass of the conversation loop
	// applies the list it reads.
	services []config.Service
	relays   *relay.Set

	// shadow is a shadow run: the conversation loop alone, on a forge that
	// writes nothing (docs/running.md).
	shadow bool
	// hub is a hub-connected daemon, which takes its installation tokens
	// from the hub, for its own repo alone, in place of the App's key.
	hub bool

	// repos reaches the repos beside this one, through the App's
	// installation on each, for the loops that file issues there and
	// wait on them. A hub-connected daemon reaches none (hubRepos).
	repos forge.Repos

	bench *bench.Bench
	talk  *converse.Loop
	queue *mergequeue.Queue
	// tagger tags the base branch when a root completes, for the merge
	// queue and the conversation loop both (docs/tagging.md).
	tagger *release.Tagger
	work   *work.Loop
}

// config reads the config from the repo's default branch, as of the last
// sync; a shadow run can name another branch. base_branch defaults to the
// default branch. A hub-connected daemon refuses a repos list, which it
// can't reach, as config.Load refuses a config it can't parse, so startup
// and each pass report it alike.
func (d *daemon) config(ctx context.Context) (*config.Config, error) {
	cfg, err := config.Load(ctx, repo.On{Repo: d.clone, Branch: d.configBranch}, d.own)
	if err != nil {
		return nil, err
	}
	if d.hub && len(cfg.Repos) > 0 {
		noun := "repos"
		if len(cfg.Repos) == 1 {
			noun = "repo"
		}
		return nil, fmt.Errorf("load config: repos lists %d %s, which a hub-connected daemon can't reach", len(cfg.Repos), noun)
	}
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = d.defaultBranch
	}
	return cfg, nil
}

// roster reads who may do what, from CODEOWNERS on the base branch and the
// repo's permissions. It is read again for every pass, so a change takes
// effect on the next one.
func (d *daemon) roster(ctx context.Context) (*authority.Roster, error) {
	cfg, err := d.config(ctx)
	if err != nil {
		return nil, err
	}
	return authority.Load(ctx, repo.On{Repo: d.clone, Branch: cfg.BaseBranch}, d.access)
}

// mode is how the daemon runs: for real, or as a shadow run, on every open
// issue or only on those named.
type mode struct {
	shadow bool
	issues []int
	// configBranch, in a shadow run, is the branch to read the config
	// from in place of the default branch: for trying a config, such as a
	// new version's, before it is merged.
	configBranch string
}

// startDaemon runs the startup steps after the key or worker token check:
// the client, the App's slug, the bare clone, synced, the config, the branch
// rules, and what a crash left in the run dirs. It returns the daemon, ready
// to run. It acts with the App's key, or, for a hub-connected daemon, with
// src, the hub's source, and no key.
func startDaemon(ctx context.Context, set settings, key []byte, src *hub.Source, cred agent.Cred, m mode) (*daemon, error) {
	var client *github.Client
	var slug string
	var err error
	if src != nil {
		if client, slug, err = hubClient(ctx, set, src); err != nil {
			return nil, err
		}
	} else {
		client, err = github.New(github.Config{AppID: set.appID, InstallationID: set.installationID, Key: key, BaseURL: apiURL})
		if err != nil {
			return nil, fmt.Errorf("creating the GitHub client: %w", err)
		}
		slug, err = client.AppSlug(ctx)
		if err != nil {
			return nil, fmt.Errorf("reading the App's slug: %w", err)
		}
	}
	ghRepo, _, err := client.Repositories.Get(ctx, set.owner, set.name)
	if err != nil {
		return nil, fmt.Errorf("reading %s/%s: %w", set.owner, set.name, err)
	}
	d := &daemon{
		own:           set.owner + "/" + set.name,
		shadow:        m.shadow,
		hub:           src != nil,
		clone:         repo.New(gitRemote(set.owner, set.name), filepath.Join(workDir, set.name+".git")),
		defaultBranch: ghRepo.GetDefaultBranch(),
		access:        authority.GitHub{API: client.Client, Owner: set.owner, Repo: set.name},
	}
	if d.defaultBranch == "" {
		return nil, fmt.Errorf("%s/%s has no default branch", set.owner, set.name)
	}
	d.configBranch = d.defaultBranch
	if m.shadow && m.configBranch != "" {
		d.configBranch = m.configBranch
	}
	uid, err := agentCredential(agentUser)
	if err != nil {
		return nil, fmt.Errorf("looking up %s: %w", agentUser, err)
	}
	proxy := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	ws := &workspace.Workspace{Bare: d.clone.Dir(), RunsDir: filepath.Join(workDir, "runs"), ContextDir: runDir, Credential: uid}
	// The two loops' runs overlap, and all are agent's processes: the
	// count keeps one run's cleanup from killing the other's.
	agentRuns := &agent.Runs{}
	d.bench = &bench.Bench{
		Repo: d.clone, Token: client.Token, Workspace: ws, AppSlug: slug, BundleDir: stateDir, Runs: agentRuns,
		Runner: &agent.Runner{Claude: claudePath, StateDir: stateDir, Credential: uid, Runs: agentRuns},
		Env:    agent.Env(cred, proxy, agentHome),
		Config: d.config, Now: client.Now,
	}
	if err := d.bench.Sync(ctx); err != nil {
		return nil, fmt.Errorf("syncing the clone: %w", err)
	}
	cfg, err := d.config(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading the config from %s: %w", d.configBranch, err)
	}
	if _, err := d.roster(ctx); err != nil {
		return nil, fmt.Errorf("reading who may approve: %w", err)
	}
	// usage_limit.pattern is read once, so a change takes effect on restart.
	if d.bench.Gate, err = agent.NewGate(cfg.UsageLimit.Pattern); err != nil {
		return nil, fmt.Errorf("the usage-limit gate: %w", err)
	}
	d.allow = cfg.Network.Allow
	d.services, d.relays = cfg.Network.Relays(), relay.New()
	// The verify commands run as agent, through the egress proxy, with no
	// credential, under verify.command_timeout as the config gives it when
	// each command starts.
	d.bench.Commands = &verify.Commands{Workspace: ws, Credential: uid, Proxy: proxy, Runs: agentRuns, Timeout: func() time.Duration {
		if cfg, err := d.config(context.WithoutCancel(ctx)); err == nil {
			return cfg.Verify.CommandTimeout
		}
		return cfg.Verify.CommandTimeout
	}}
	// A shadow run pushes nothing, so it needs no rules on its branches.
	if !m.shadow {
		if err := checkBranchRules(ctx, client, set.owner, set.name); err != nil {
			return nil, fmt.Errorf("checking the issuedog branches ruleset: %w", err)
		}
	}
	if err := ws.Sweep(ctx, ""); err != nil {
		return nil, fmt.Errorf("removing what earlier runs left: %w", err)
	}

	var f forge.Forge = &ghforge.Forge{Client: client, Owner: set.owner, Repo: set.name}
	// Built here, it asks GitHub nothing until a repo is reached.
	d.repos = &ghforge.Repos{Client: client, Owner: set.owner, Repo: set.name, AppSlug: slug}
	if d.hub {
		// The hub's installation tokens reach the daemon's own repo alone.
		d.repos = hubRepos{}
	}
	if m.shadow {
		f = &shadow.Forge{Real: f, AppSlug: slug, Only: m.issues}
		d.repos = &shadow.Repos{Real: d.repos}
		logr.Infof("this is a shadow run: it writes nothing to GitHub, builds nothing and merges nothing, but each turn is a real run of Claude")
	}
	locks := &nodelock.Locks{}
	d.tagger = &release.Tagger{Forge: f, Git: d.bench, Next: release.Versions{History: d.clone}}
	d.talk = &converse.Loop{Forge: f, Asker: d.bench, AppSlug: slug, Locks: locks, MaxAttempts: int(cfg.Loop.MaxAttempts), Settle: 2 * time.Second,
		Others: d.repos, Own: d.own,
		Roles: func(ctx context.Context) (converse.Roles, error) { return d.roster(ctx) }}
	d.queue = &mergequeue.Queue{Forge: f, Git: d.bench, AppSlug: slug, Locks: locks,
		Tagger: d.tagger,
		Roles:  func(ctx context.Context) (mergequeue.Roles, error) { return d.roster(ctx) },
		Tags: func(ctx context.Context) (string, error) {
			cfg, err := d.config(ctx)
			if err != nil {
				return "", err
			}
			return cfg.Tags, nil
		},
		BaseBranch: func(ctx context.Context) (string, error) {
			cfg, err := d.config(ctx)
			if err != nil {
				return "", err
			}
			return cfg.BaseBranch, nil
		},
		Attention: func(ctx context.Context) ([]config.AttentionRule, error) {
			cfg, err := d.config(ctx)
			if err != nil {
				return nil, err
			}
			return cfg.Attention, nil
		}}
	var runs atomic.Int64
	d.work = &work.Loop{Forge: f, Bench: d.bench, AppSlug: slug, Locks: locks, Others: d.repos,
		Roles: func(ctx context.Context) (work.Roles, error) { return d.roster(ctx) },
		Settings: func(ctx context.Context) (work.Settings, error) {
			cfg, err := d.config(ctx)
			if err != nil {
				return work.Settings{}, err
			}
			set := work.Settings{BaseBranch: cfg.BaseBranch, Commands: cfg.Verify.Commands, MaxAttempts: int(cfg.Loop.MaxAttempts),
				Attention: cfg.Attention}
			if cfg.App != nil {
				set.AppURL = cfg.App.URL
			}
			return set, nil
		},
		NewID: func() string {
			return fmt.Sprintf("%s-%d", client.Now().UTC().Format("20060102T150405"), runs.Add(1))
		}}
	logr.Infof("running as %s[bot] on %s/%s, with pull requests into %s", slug, set.owner, set.name, cfg.BaseBranch)
	return d, nil
}

// run runs both loops until ctx is done, or until a pass finds that the hub
// refused the worker token, as one revoked, which stops both loops and is
// returned.
func (d *daemon) run(ctx context.Context) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var wg sync.WaitGroup
	wg.Go(func() { d.loop(ctx, stop, "conversation", d.talkPass) })
	if !d.shadow {
		wg.Go(func() { d.loop(ctx, stop, "work", d.workPass) })
	}
	wg.Wait()
	if err := context.Cause(ctx); errors.Is(err, hub.ErrUnauthorized) {
		return err
	}
	return nil
}

// loop makes passes until ctx is done. After a pass that did nothing, or
// failed, it sleeps for loop.idle_sleep; after one that did something it
// goes straight on, as there may be more to do. A pass whose error says the
// hub refused the worker token ends it, and stops ctx with that error, so
// the other loop ends too.
func (d *daemon) loop(ctx context.Context, stop context.CancelCauseFunc, name string, pass func(context.Context) (bool, error)) {
	for ctx.Err() == nil {
		busy, err := pass(ctx)
		switch {
		case errors.Is(err, hub.ErrUnauthorized):
			stop(fmt.Errorf("%s loop: %w", name, err))
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, converse.ErrUsageLimit), errors.Is(err, work.ErrUsageLimit):
			logr.Warnf("%s loop: %v", name, err)
			busy = false
		case err != nil:
			logr.Errorf("%s loop: %v", name, err)
			busy = false
		}
		if busy {
			continue
		}
		idle := time.Minute
		if cfg, err := d.config(ctx); err == nil {
			idle = cfg.Loop.IdleSleep
		}
		select {
		case <-ctx.Done():
		case <-time.After(idle):
		}
	}
}

// talkPass is one pass of the conversation loop, then one of the merge
// queue. The merge queue makes no runs of Claude, so it shares the
// goroutine and never waits behind a build.
func (d *daemon) talkPass(ctx context.Context) (bool, error) {
	if err := d.bench.Sync(ctx); err != nil {
		return false, fmt.Errorf("sync: %w", err)
	}
	cfg, err := d.config(ctx)
	if err != nil {
		return false, err
	}
	// network.services is read on each pass, so a change to it opens and
	// closes relays on the next pass after it merges.
	d.relays.Apply(cfg.Network.Relays())
	d.talk.MaxAttempts = int(cfg.Loop.MaxAttempts)
	d.talk.Repos = cfg.Repos
	// Without tags: semver the loop has no tagger, and tags nothing.
	d.talk.Tagger, d.talk.BaseBranch = nil, cfg.BaseBranch
	if cfg.Tags == config.TagsSemver {
		d.talk.Tagger = d.tagger
	}
	acted, talkErr := d.talk.Pass(ctx)
	if d.shadow {
		return acted > 0, talkErr
	}
	merged, mergeErr := d.queue.Pass(ctx)
	return acted > 0 || merged, errors.Join(talkErr, mergeErr)
}

func (d *daemon) workPass(ctx context.Context) (bool, error) {
	return d.work.Pass(ctx)
}

// hubClient builds the GitHub client on src, the hub's source, and checks
// that the worker token is for the repo ISSUEDOG_REPO names, as GitHub
// names it, ignoring case. It returns the client and the App's slug, both
// from the hub's info endpoint.
func hubClient(ctx context.Context, set settings, src *hub.Source) (*github.Client, string, error) {
	client, err := github.NewFromSource(ctx, src, github.Config{BaseURL: apiURL})
	if err != nil {
		return nil, "", fmt.Errorf("creating the GitHub client on the hub: %w", err)
	}
	slug, err := client.AppSlug(ctx) // read already, so no request
	if err != nil {
		return nil, "", fmt.Errorf("reading the App's slug: %w", err)
	}
	installation, err := src.InstallationID(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("reading the installation from the hub: %w", err)
	}
	hubRepo, err := src.Repo(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("reading the repo from the hub: %w", err)
	}
	if own := set.owner + "/" + set.name; !strings.EqualFold(hubRepo, own) {
		return nil, "", fmt.Errorf("the hub gave the worker token for %s, and ISSUEDOG_REPO is %s", hubRepo, own)
	}
	logr.Infof("the hub gave the App %s and its installation %d on %s", slug, installation, hubRepo)
	return client, slug, nil
}

// errBeside is wrapped by every error of hubRepos.
var errBeside = errors.New("a hub-connected daemon can't reach a repo beside its own")

// hubRepos is a hub-connected daemon's forge.Repos. The hub's installation
// tokens reach the daemon's own repo alone, so every method is an error
// wrapping errBeside that names the repo.
type hubRepos struct{}

var _ forge.Repos = hubRepos{}

func beside(repo string) error {
	return fmt.Errorf("%s is beside the daemon's own repo: %w", repo, errBeside)
}

func (hubRepos) Installed(_ context.Context, repo string) (bool, error) {
	return false, beside(repo)
}

func (hubRepos) File(_ context.Context, repo, _, _ string) (int, error) {
	return 0, beside(repo)
}

func (hubRepos) Filed(_ context.Context, repo, _ string) ([]forge.Filed, error) {
	return nil, beside(repo)
}

func (hubRepos) State(_ context.Context, repo string, _ int) (forge.IssueState, error) {
	return "", beside(repo)
}

func (hubRepos) MovedTo(_ context.Context, repo string, _ int) (string, error) {
	return "", beside(repo)
}

func (hubRepos) BlockBy(_ context.Context, _ int, repo string, _ int) error {
	return beside(repo)
}

func (hubRepos) UnblockBy(_ context.Context, _ int, repo string, _ int) error {
	return beside(repo)
}
