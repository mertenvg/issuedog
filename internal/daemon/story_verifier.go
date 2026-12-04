package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
	"github.com/mertenvg/issuedog/internal/workspace"
)

// StoryVerifier is the Stage at planned (SPEC §10.3, §12): it judges a due
// story on the commit its story commands ran on, once per tip and
// sub-issue list. Only storyVerify starts it (Daemon.storyPassed).
type StoryVerifier struct {
	Daemon *Daemon
}

// Agent is "story-verifier", with the verifier's settings and labels.
func (*StoryVerifier) Agent() string { return string(state.StoryVerifier) }

// RunsAfterChecks keeps the StoryVerifier out of the ordinary stage pass,
// and gives its run a fresh, empty HOME, as the verifier's.
func (*StoryVerifier) RunsAfterChecks() {}

// Schema is the shipped story verifier schema (SPEC §3.4).
func (*StoryVerifier) Schema() []byte {
	schema, err := agent.StageSchema(storyVerifierAgent)
	if err != nil {
		logr.Errorf("the story verifier has no schema: %v", err)
		return nil
	}
	return schema
}

// Pending reports whether the issue is a story at planned by its markers
// (storyIssue) with its story commands' results kept, and no clean
// story-verify marker naming their tip and sub-issue list. It costs no
// request.
func (v *StoryVerifier) Pending(in Input) bool {
	if story, err := storyIssue(in.S, v.Daemon.Step.AppSlug, in.Dirt.Has); err != nil || !story || in.Issue.Stage != state.Planned {
		return false
	}
	p, ok := v.Daemon.storyPassed[in.S.Number]
	return ok && !storyVerified(in.Issue, p.Tip, p.Children)
}

// Start names the run's start (Starter): the commit its story commands ran
// on, alone, as its StoryTip too, with Against naming it and its branch,
// "" for main. It refuses a story with no results kept, or whose commit
// isn't that one now (storyMoved).
func (v *StoryVerifier) Start(ctx context.Context, in Input) (runStart, error) {
	p, ok := v.Daemon.storyPassed[in.S.Number]
	if !ok {
		return runStart{}, fmt.Errorf("#%d has no results of its story commands kept", in.S.Number)
	}
	why, err := v.Daemon.storyMoved(ctx, in.S, p.Tip)
	if err == nil && why != "" {
		err = errors.New(why)
	}
	if err != nil {
		return runStart{}, err
	}
	return runStart{Commits: workspace.Commits{Start: p.Tip}, Against: VerifyTarget{Branch: p.Branch, SHA: p.Tip}, StoryTip: p.Tip}, nil
}

// storyMoved returns why story s's results of its story commands, as kept,
// aren't of tip and its commit now, as the bare clone holds it, its
// branch's tip or main's commit with no branch, or "" when they are. It
// costs no request.
func (d *Daemon) storyMoved(ctx context.Context, s *github.Snapshot, tip string) (string, error) {
	p, ok := d.storyPassed[s.Number]
	if !ok || p.Tip != tip {
		return fmt.Sprintf("no results of its story commands on %s are kept, as after a restart", tip), nil
	}
	branch, now, err := d.storyBranch(ctx, s)
	switch {
	case errors.Is(err, errTwoBranches):
		return err.Error(), nil
	case err != nil:
		return "", err
	case p.Branch == "" && now != "":
		return fmt.Sprintf("its branch %s was cut since its story commands ran on main's %s", branch, tip), nil
	case p.Branch == "":
		if now, err = d.Clone.Resolve(ctx, "main"); err != nil {
			return "", fmt.Errorf("read main: %w", err)
		}
	}
	if now != tip {
		return fmt.Sprintf("its tip moved from %s to %q, so its story commands run there first", tip, now), nil
	}
	return "", nil
}

// Context returns the story verifier's files (storyVerifierContext) for
// in.S, judged at in.Head on in.Against's branch, with in.Checks, reading
// its sub-issues once. An error is a setup failure.
func (v *StoryVerifier) Context(ctx context.Context, in Input) (map[string][]byte, error) {
	subs, err := plannerSubIssues(ctx, v.Daemon.Step.Applier, in.S.Number)
	if err != nil {
		return nil, fmt.Errorf("story verifier context for #%d: %w", in.S.Number, err)
	}
	return storyVerifierContext(ctx, v.Daemon, in, subs, in.Checks, storyVerifyTarget{Branch: in.Against.Branch, Tip: in.Head, Issue: in.Issue})
}
