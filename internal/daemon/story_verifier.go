package daemon

import (
	"context"
	"fmt"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// StoryVerifier is the Stage at planned (SPEC §10.3, §12). It judges a due
// story, once its story commands ran on its tip, or on main's commit for a
// story with no branch, in a fresh process that shares no context with the
// implementer or the task verifier (SPEC §3). Only storyVerify starts it,
// once per tip and sub-issue list (Daemon.storyPassed). Its Daemon gives
// the config, trust and clone of the moment.
type StoryVerifier struct {
	Daemon *Daemon
}

// Agent is "story-verifier", which has the verifier's settings and labels
// (state.RunSettings).
func (*StoryVerifier) Agent() string { return string(state.StoryVerifier) }

// RunsAfterChecks marks the StoryVerifier as an AfterChecks Stage, so the
// ordinary stage pass never runs it, and its run gets a fresh, empty HOME,
// as the verifier's does.
func (*StoryVerifier) RunsAfterChecks() {}

// Schema is the shipped story verifier schema, which nothing overrides
// (SPEC §3.4). It's embedded, so it can't be missing; if it were, the
// error is logged and the nil schema fails to compile, which Runs reports
// as a setup failure, so no run starts.
func (*StoryVerifier) Schema() []byte {
	schema, err := agent.StageSchema(storyVerifierAgent)
	if err != nil {
		logr.Errorf("the story verifier has no schema: %v", err)
		return nil
	}
	return schema
}

// Pending reports whether the story verifier has work on the issue: it's at
// planned, as its markers set it, it's a story or an epic planned into
// tasks (storyIssue), its story commands' results are kept for its tip and
// sub-issue list (Daemon.storyPassed), and no clean story-verify marker
// names them (storyVerified). It reads only memory and in, so it costs no
// request.
func (v *StoryVerifier) Pending(in Input) bool {
	if in.Issue.Stage != state.Planned {
		return false
	}
	if story, err := storyIssue(in.S, v.Daemon.Step.AppSlug, in.Dirt.Has); err != nil || !story {
		return false
	}
	p, ok := v.Daemon.storyPassed[in.S.Number]
	return ok && !storyVerified(in.Issue, p.Tip, p.Children)
}

// Start names the run's start (Starter): the commit the story's commands
// ran on, alone, as Commits.Start and StoryTip, with Against naming it and
// its branch, or "" for main. It refuses a story with no results kept, and
// one whose commit isn't the story's now, as the bare clone holds it: its
// branch's tip, or main's commit for a story with no branch, which a sync
// since may have moved, so the commands run again first (storyVerify). It
// reads only memory and the bare repo, so it costs no request.
func (v *StoryVerifier) Start(ctx context.Context, in Input) (runStart, error) {
	d, n := v.Daemon, in.S.Number
	p, ok := d.storyPassed[n]
	if !ok {
		return runStart{}, fmt.Errorf("#%d has no results of its story commands kept", n)
	}
	branch, tip, err := d.storyBranch(ctx, in.S)
	if err != nil {
		return runStart{}, err
	}
	switch {
	case p.Branch == "" && tip != "":
		return runStart{}, fmt.Errorf("#%d's story commands ran on main's %s, and its branch %s was cut since", n, p.Tip, branch)
	case p.Branch == "":
		if tip, err = d.Clone.Resolve(ctx, "main"); err != nil {
			return runStart{}, fmt.Errorf("read main: %w", err)
		}
	}
	if tip != p.Tip {
		return runStart{}, fmt.Errorf("#%d's tip is %q, not %s, which its story commands ran on", n, tip, p.Tip)
	}
	return runStart{Commits: workspace.Commits{Start: p.Tip}, Against: VerifyTarget{Branch: p.Branch, SHA: p.Tip}, StoryTip: p.Tip}, nil
}

// Context returns the story verifier's context files (storyVerifierContext)
// for in.S, judged at in.Head on in.Against's branch, with in.Checks its
// story commands' results. It reads the story's sub-issues once
// (plannerSubIssues), one request a page, when the run starts. An error is
// a setup failure, so no run starts and it isn't counted.
func (v *StoryVerifier) Context(ctx context.Context, in Input) (map[string][]byte, error) {
	subs, err := plannerSubIssues(ctx, v.Daemon.Step.Applier, in.S.Number)
	if err != nil {
		return nil, fmt.Errorf("story verifier context for #%d: read its sub-issues: %w", in.S.Number, err)
	}
	t := storyVerifyTarget{Branch: in.Against.Branch, Tip: in.Head, Issue: in.Issue}
	return storyVerifierContext(ctx, v.Daemon, in, subs, in.Checks, t)
}
