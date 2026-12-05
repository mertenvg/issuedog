package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file starts a follow-up (SPEC §6.2, §10.2): an issue the App filed
// with an origin marker naming the verify that found it, which its first
// move takes intake → ready as it's filed (followUpsFile), or on its next
// visit, for one filed before filing wrote that move, or left at intake by
// a crash (FollowUpStart).

// followUpWaits reports whether s may be a follow-up waiting at intake for
// its first move: open, with stage:intake, in any case, and filed by the
// App. It reads only s, so it costs no request: Iterate visits such an
// issue on every pass (SPEC §8.1).
// Whether it is a follow-up is followUpAtIntake's to judge, from its
// origin marker, as only Derive reads that, with the issue's dirty content.
func followUpWaits(s *github.Snapshot, appSlug string) bool {
	return !s.Closed && state.IsApp(s.Author, appSlug) && slices.ContainsFunc(s.Labels, func(l string) bool {
		stage, ok := state.ParseLabel(l)
		return ok && stage == state.Intake
	})
}

// followUpAtIntake reports whether s, whose state is is, is a follow-up
// at intake (SPEC §10.2): open, at intake, with a follow-up's origin marker
// (state.Item.FollowUp), and still a task. One retyped is left to the type
// check (SPEC §5.3), which reports it. FollowUpStart acts only on such an
// issue, and the digest lists it as a follow-up (waitFind), so the two
// agree.
func followUpAtIntake(s *github.Snapshot, is state.Issue) bool {
	if s.Closed || is.Stage != state.Intake || !is.Item.FollowUp {
		return false
	}
	class, err := state.ClassOf(is.Item)
	return err == nil && class == state.ClassTask
}

// firstTrustedThumb returns the 👍 that a reaction command takes from
// reactions (SPEC §6.1, §9.2), or nil if none counts: the earliest, by
// reaction ID, whose user trust trusts and isn't a bot, so neither the App
// nor any other bot counts, whatever trust says, and that named, if set,
// doesn't name, as a 👍 a marker names already has been taken (SPEC §5.2).
// Trust is asked about each 👍 in that order, until one is trusted, so
// reactions may come in any order. A spec approval (ApproveByReaction), a
// hand-off's end (HandoffByReaction) and a flag's answer (FlagByReaction)
// all take their 👍 by it, so they can't drift apart. A failed trust check
// is an error.
func firstTrustedThumb(ctx context.Context, trust github.Trust, reactions []github.Reaction, named func(id int64) bool) (*github.Reaction, error) {
	// Oldest first, so the first trusted one is the 👍 to take.
	sorted := slices.SortedFunc(slices.Values(reactions), func(x, y github.Reaction) int { return cmp.Compare(x.ID, y.ID) })
	for _, r := range sorted {
		if r.Content != "+1" || r.User.Type == "Bot" || named != nil && named(r.ID) {
			continue
		}
		t, err := trust.Trusted(ctx, r.User.Login)
		if err != nil {
			return nil, fmt.Errorf("trust %s: %w", r.User.Login, err)
		}
		if t {
			return &r, nil
		}
	}
	return nil, nil
}

// followUpAddendumOf is the ID of the addendum comment on story that names
// child, a follow-up filed under it (SPEC §5, addendum), or false if none
// does: the first comment the App wrote with an addendum marker naming
// child, never edited. It reads only story, the snapshot the daemon holds,
// so it costs no request. The App never edits an addendum, so an edit is
// someone else's, or the App's note on content someone else edited (SPEC
// §5.1): that addendum counts for nothing.
func followUpAddendumOf(story *github.Snapshot, child int, appSlug string) (int64, bool) {
	for _, c := range story.Comments {
		if !c.Edit.At.IsZero() {
			continue
		}
		for _, m := range github.TrustedMarkers(c.Author, c.Body, appSlug) {
			if n, ok := addendumOf(m); ok && n == child {
				return c.ID, true
			}
		}
	}
	return 0, false
}

// FollowUpStart returns the trigger for Step.Reactions that gives st's
// follow-up at intake its first move (SPEC §6.2, §10.2), as for one filed
// before filing wrote that move, or one a crash left between its filing
// and its move: intake → ready on TriggerCreated, keyed run=<run id> by
// the verifier run its origin names, with the text filing writes
// (followUpCreated). It acts only on an open task at intake that Derive
// reads as a follow-up (followUpWaits, followUpAtIntake) with no move of
// the App's that stands for its first (childMoved), as an owner's stage
// change back to intake is, and moves s itself (firstMoveOn), so it costs
// no read, and the rest of the visit, the digest's among it, sees the
// move. A held one gets its move once a hold ends back at intake. No 👍 is
// read: a 👍 on a follow-up, or on its addendum, writes nothing.
func FollowUpStart(st *Step) func(ctx context.Context, a *Applier, s *github.Snapshot, d Dirt) error {
	return func(ctx context.Context, a *Applier, s *github.Snapshot, d Dirt) error {
		is := state.Derive(s, a.AppSlug, d.Has)
		if !followUpWaits(s, a.AppSlug) || !followUpAtIntake(s, is) || childMoved(s, a.AppSlug, d.Has) {
			return nil
		}
		o := is.Origin
		if err := st.firstMoveOn(ctx, s.Number, s, d.Has, state.Ready, followUpKey(o.Run), followUpCreated(o.Verify, o.Item, o.Run)); err != nil {
			return fmt.Errorf("follow-up start of %s/%s#%d: %w", a.Owner, a.Repo, s.Number, err)
		}
		logr.Infof("%s/%s#%d: gave the follow-up of candidate %s of #%d's pass in run %s its first move",
			a.Owner, a.Repo, s.Number, o.Item, o.Verify, o.Run)
		return nil
	}
}

// followUpKey is the key of the first move of a follow-up of run's pass:
// run=<run>, the verifier run its origin names (SPEC §5).
func followUpKey(run string) state.Key { return state.Key{Field: "run", ID: run} }

// followUpCreated is what the first move's comment of the follow-up of
// candidate item of run's pass on task opens with (firstMove).
func followUpCreated(task int, item, run string) string {
	return fmt.Sprintf("Filed from #%d's verification, as %s of run %s's pass.", task, item, run)
}
