package daemon

import (
	"fmt"
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file checks and renders the implementer's hand-off (SPEC §9.3,
// §12): an action only the owner can do blocks the task, so Apply moves it
// to needs-human with this comment, which /done or a trusted 👍 on it ends
// (handback.go). The attempt cap's hand-off (capHandoff, SPEC §8.3) has
// the same form, with its own opening and fields, and so have the verify
// cap's (renderVerifyCapHandoff), the verifier's failed runs'
// (renderVerifierCapHandoff) and the planner's failed runs' on a task
// re-planned at its cap (renderReplanCapHandoff). The implementer's hand-off has a kind
// (humanKinds), which its comment shows on the Kind line after the Goal.
// The daemon's own hand-offs, these and the ones for a person's head that
// fails rule 2 and for a task's PR, have the kind settings, and their
// fields say what only the owner holds that their cause is in.

// handoffTask is h as a human task's fields, so a hand-off is checked
// (checkHumanTask) and rendered (humanFields) as a human task is. Its
// "Done when" is the agent's text, with no check: a hand-off has no check
// the daemon runs (SPEC §9.3).
func handoffTask(h implementerHandoffFields) planHumanTask {
	return planHumanTask{Kind: h.Kind, Goal: h.Goal, WhyBlocks: h.WhyBlocks, Steps: h.Steps, Links: h.Links,
		EstimatedTime: h.EstimatedTime, DoneWhen: planDoneWhen{Text: h.DoneWhen}}
}

// checkHandoff is checkImplementer's rules for a handoff outcome: it has a
// hand-off, and no title, summary or questions (rule outcome); every field
// of SPEC §9.3's template is filled, at least one step and one link
// included, and each is one line (checkHumanTask, rule human-task or
// one-line); its kind is one of humanKinds (rule human-kind), and its goal
// doesn't test, confirm or check something (rule human-goal), each failure
// naming "the hand-off"; and its comment, as renderHandoff posts it for f,
// is within maxText less textRoom (rule length).
func checkHandoff(out implementerOutput, f implementerFacts, fail func(string, string, ...any)) {
	if out.Handoff == nil {
		fail(ruleOutcome, "handoff has a hand-off")
	}
	if out.Title != nil {
		fail(ruleOutcome, "handoff has no title")
	}
	if out.Summary != nil {
		fail(ruleOutcome, "handoff has no summary")
	}
	if out.Questions != nil {
		fail(ruleOutcome, "handoff has no questions")
	}
	if out.Handoff == nil {
		return
	}
	checkHumanTask("the hand-off", handoffTask(*out.Handoff), true, fail)
	if n := textLen(renderHandoff(handoffIntro, *out.Handoff, f.Issue, f.Notify)) + decisionsLen(out.Decisions); n > maxText-textRoom {
		fail(ruleLength, "the comment is %d characters, over %d", n, maxText-textRoom)
	}
}

// The hand-off comment's own words: what it is, and how to end it.
const (
	handoffIntro  = "The implementer needs an action only you can do before it can go on with this task."
	handoffFinish = "When it's done, reply `/done` on this issue or react 👍 to this comment, and the task goes back to `ready`."
)

// renderHandoff is the hand-off comment of task n (SPEC §9.3), escaped:
// intro, which says why the task waits on the owner, handoffIntro for the
// implementer's own hand-off, then the template's fields as a human
// task's body has them (humanFields), then handoffFinish, then the cc line
// for notify. Its "Why it blocks" names the task, "#<n> can't proceed
// until <reason>" (humanWhyBlocks), and its "Done when" is h's text
// (inline), as a human task's plain-text one is. Nothing is checked here:
// Apply renders only output that passed checkHandoff.
func renderHandoff(intro string, h implementerHandoffFields, n int, notify []string) string {
	return renderHandoffEnding(intro, h, handoffFinish, n, notify)
}

// renderHandoffEnding is renderHandoff with finish, the line that says how
// to end the hand-off, in handoffFinish's place, for a hand-off whose end
// isn't only /done, as when reopening the PR or closing the issue is one
// way to end it (renderPRClosedHandoff, renderUntrustedMergeHandoff).
func renderHandoffEnding(intro string, h implementerHandoffFields, finish string, n int, notify []string) string {
	t := handoffTask(h)
	parts := []string{
		intro,
		humanFields(t, humanWhyBlocks(t.WhyBlocks, []int{n}, n), orNone(inline(t.DoneWhen.Text))),
		finish,
	}
	return github.Escape(strings.Join(append(parts, ccLines(notify)...), "\n\n"))
}

// capHandoffFields are the fields of the attempt cap's hand-off (SPEC
// §8.3, §9.3), in the daemon's own words, as no run gave any: the kind
// settings, and what only the owner holds that the runs need, the
// implementer's settings and the attempt cap in the config on main, and
// the Claude account's limits. It has no links: what to change depends on
// why the runs failed, which its opening says (renderCapHandoff).
var capHandoffFields = implementerHandoffFields{
	Kind: humanKindSettings,
	Goal: "Set what only you hold that the implementer's runs on this task need: its model, effort, timeout and turns in `stages` and the attempt cap, " +
		"`loop.max_attempts`, in `.issuedog/config.yaml` on `main`, and the Claude account's limits.",
	WhyBlocks: "what made its implementer runs fail is fixed",
	Steps: []string{
		"Read why the last run failed, above, or in the daemon's log.",
		"If a setting made it fail, change it in `.issuedog/config.yaml` on `main`. If the Claude account's limits did, raise them, or wait until they reset.",
		"Reply `/done` or react 👍 for a new round.",
	},
	DoneWhen:      "The implementer's settings on `main` and the Claude account's limits are as you want them for a new round.",
	EstimatedTime: "It depends on why the runs failed.",
}

// renderCapHandoff is the attempt cap's hand-off comment on task n (SPEC
// §8.3, §9.3), escaped: renderHandoff with capHandoffFields, of the kind
// settings and naming what only the owner holds, opening with the task's
// attempts attempts in its round failing, its implementer's runs and its
// verifies alike, then that the last was a run that failed,
// and why, failure, as the cap's state error quotes it
// (Lease.PublicFailure, publicCauseText): fenced, or for
// publicCauseLogged, a pointer to the daemon's log. With no failure, as
// when findings below the cap reached a loop.max_attempts lowered since,
// whose findings are on the task already, or from a lease written before
// it was kept, it says nothing of why, and the digest's item says nothing
// of the last attempt either (capHandoffSaysWhy). It never quotes
// findings: when the head of the round's last attempt fails verify, the
// hand-off is renderVerifyCapHandoff's, at verifying. On a task re-planned
// before, history, the account of each round and the re-plan
// (renderReplanHistory), follows that opening; with none, it's "".
func renderCapHandoff(attempts int, failure, history string, n int, notify []string) string {
	intro := fmt.Sprintf("This task's %d attempts in this round failed, so I've stopped running the implementer here.", attempts)
	if failure != "" {
		if failure == publicCauseLogged {
			failure = ""
		}
		intro += publicCauseText(capCauseWhat, failure)
	}
	if history != "" {
		intro += "\n\n" + history
	}
	return renderHandoff(intro, capHandoffFields, n, notify)
}

// capCauseWhat is what the attempt cap's hand-off says failed last, in
// publicCauseText's paragraph, when a run did.
const capCauseWhat = "attempt, a run,"

// verifierCapFields are the fields of the hand-off for the verifier's
// failed runs (SPEC §8.3, §9.3), in the daemon's own words, as no run gave
// any: the kind settings, and what only the owner holds that the runs
// need, the verifier's settings and the attempt cap in the config on main,
// and the Claude account's limits. It has no links: what to change depends
// on why the runs failed, which its opening says
// (renderVerifierCapHandoff).
var verifierCapFields = implementerHandoffFields{
	Kind: humanKindSettings,
	Goal: "Set what only you hold that the verifier's runs on this task need: its model, effort, timeout and turns in `stages` and the attempt cap, " +
		"`loop.max_attempts`, in `.issuedog/config.yaml` on `main`, and the Claude account's limits.",
	WhyBlocks: "what made its verifier runs fail is fixed",
	Steps: []string{
		"Read why the last run failed, above, or in the daemon's log.",
		"If a setting made it fail, change it in `.issuedog/config.yaml` on `main`, or the prompt in `.issuedog/prompts/verifier.md`. If the Claude account's limits did, raise them, or wait until they reset.",
		"Reply `/done` or react 👍 for a new round.",
	},
	DoneWhen:      "The verifier's settings on `main` and the Claude account's limits are as you want them for a new round.",
	EstimatedTime: "It depends on why the runs failed.",
}

// renderVerifierCapHandoff is the hand-off comment on task n when the
// verifier's runs on its head failed (SPEC §8.3, §9.3), escaped:
// renderHandoff with verifierCapFields, of the kind settings and naming
// what only the owner holds, opening with the attempts runs in a row that
// failed, loop.max_attempts or more, as a limit lowered since may
// be below them, that they say nothing of the head and use none of the
// task's attempts, then why the last failed, failure, as the cap's state
// error quotes it (Lease.PublicFailure, publicCauseText): fenced, or for
// publicCauseLogged, a pointer to the daemon's log. A run always failed
// last here, so it always says why, and it needs no capHandoffSaysWhy: with
// no failure, as from a lease an uncounted run wrote before a restart, it
// points to the log too. failure is the daemon's words alone (publicCause),
// so it quotes nothing of the run's output. On a task re-planned before,
// history, the account of each round and the re-plan, the task's round
// last (renderReplanHistory), comes after that, so a later cap's hand-off
// reads this round's account back from it (cappedRounds); with none, it's
// "".
func renderVerifierCapHandoff(attempts int, failure, history string, n int, notify []string) string {
	intro := fmt.Sprintf("The verifier's %d runs on this head failed, so I've stopped running it here. "+
		"That says nothing about the head, and uses none of this task's attempts.", attempts)
	if failure == publicCauseLogged {
		failure = ""
	}
	intro += publicCauseText("run", failure)
	if history != "" {
		intro += "\n\n" + history
	}
	return renderHandoff(intro, verifierCapFields, n, notify)
}

// capHandoffSaysWhy reports whether body, the attempt cap's hand-off
// comment as renderCapHandoff writes it, says why the round's last
// attempt failed: whether the paragraph after its opening is
// publicCauseText's for a run that failed last. Both are the App's own
// text, before any failure it quotes, and the comment is the App's and
// clean, as latestHandoff finds it.
func capHandoffSaysWhy(body string) bool {
	_, rest, _ := strings.Cut(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n")
	return strings.HasPrefix(rest, "The last "+capCauseWhat+" failed")
}

// capHandoffKey keys the attempt cap's move to needs-human on a task, or
// the verifier's: event=a<attempt key>, the round of attempts that reached
// the cap (attemptKey), so each round's cap moves the task once.
func capHandoffKey(attemptKey string) state.Key {
	return state.Key{Field: "event", ID: "a" + attemptKey}
}

// capHandoffMove reports whether m is the attempt cap's move of a task to
// needs-human (capHandoff): in-progress → needs-human, keyed by
// capHandoffKey, not by a run, as the implementer's own hand-off is.
func capHandoffMove(m github.Marker) bool {
	return m.Kind == "transition" && state.Stage(m.Fields["from"]) == state.InProgress &&
		state.Stage(m.Fields["to"]) == state.NeedsHuman && strings.HasPrefix(m.Fields["event"], "a")
}

// verifierCapMove reports whether m is the move of a task to needs-human
// that the verifier's failed runs make (capHandoff): verifying →
// needs-human, keyed by capHandoffKey, not as the verify cap's is
// (verifyCapMove).
func verifierCapMove(m github.Marker) bool {
	return m.Kind == "transition" && state.Stage(m.Fields["from"]) == state.Verifying &&
		state.Stage(m.Fields["to"]) == state.NeedsHuman && strings.HasPrefix(m.Fields["event"], "a")
}

// replanCapFields are the fields of the hand-off for the planner's failed
// runs on a task re-planned at its attempt cap (SPEC §8.3, §9.3), in the
// daemon's own words, as no run gave any: the kind settings, and what only
// the owner holds that the runs need, the planner's settings and the
// attempt cap in the config on main, and the Claude account's limits, or
// the task's own description, to narrow by hand. It has no links: what to
// change depends on why the runs failed, which its opening says
// (renderReplanCapHandoff).
var replanCapFields = implementerHandoffFields{
	Kind: humanKindSettings,
	Goal: "Set what only you hold that the planner's runs re-planning this task need: its model, effort, timeout and turns in `stages` and the attempt cap, " +
		"`loop.max_attempts`, in `.issuedog/config.yaml` on `main`, and the Claude account's limits, or narrow this task by hand.",
	WhyBlocks: "what made its planner runs fail is fixed, or it's narrowed by hand",
	Steps: []string{
		"Read why the last run failed, above, or in the daemon's log, and round 1's account.",
		"If a setting made it fail, change it in `.issuedog/config.yaml` on `main`, or the prompt in `.issuedog/prompts/planner.md`. If the Claude account's limits did, raise them, or wait until they reset.",
		"Or narrow this task by hand: rewrite its description with a narrower scope or a different approach.",
		"Reply `/done` or react 👍 for a new round.",
	},
	DoneWhen:      "The planner's settings on `main` and the Claude account's limits are as you want them, or this task is narrowed by hand, for a new round.",
	EstimatedTime: "It depends on why the runs failed.",
}

// renderReplanCapHandoff is the hand-off comment on task n when the
// planner's runs re-planning it at its attempt cap failed (SPEC §8.3,
// §9.3), escaped: renderHandoff with replanCapFields, of the kind settings
// and naming what only the owner holds, opening with the attempts runs in
// a row that failed, loop.max_attempts or more, then why the last failed,
// failure, as the cap's state error quotes it (Lease.PublicFailure,
// publicCauseText): fenced, or for publicCauseLogged or none, a pointer to
// the daemon's log, then round1, round one's account (replanAccount),
// under its bold line (renderRoundAccount), when found.
func renderReplanCapHandoff(attempts int, failure, round1 string, n int, notify []string) string {
	intro := fmt.Sprintf("This task's attempts in its round failed, so I re-planned it, but the planner's %d runs re-planning it failed, "+
		"so I've stopped running the planner here.", attempts)
	if failure == publicCauseLogged {
		failure = ""
	}
	intro += publicCauseText("run", failure)
	if round1 != "" {
		intro += "\n\n" + renderRoundAccount(1, round1)
	}
	return renderHandoff(intro, replanCapFields, n, notify)
}

// replanCapMove reports whether m is the move of a re-planned task to
// needs-human that the planner's failed runs make (capHandoff): planning
// → needs-human, keyed by capHandoffKey.
func replanCapMove(m github.Marker) bool {
	return m.Kind == "transition" && state.Stage(m.Fields["from"]) == state.Planning &&
		state.Stage(m.Fields["to"]) == state.NeedsHuman && strings.HasPrefix(m.Fields["event"], "a")
}
