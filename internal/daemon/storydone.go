package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
)

// A finished story (#278) waits for story verification, and no comment of
// its own says so, so the App posts one on it that mentions notify (SPEC
// §9, #1103): every child has closed, what happens next, and the cc line.
// It carries finished key=<the comment holding the story's latest move
// into planned> (storyDoneKey), so it's posted once each time the story
// finishes: a story closed, reopened and resumed back to planned moves
// into planned again, so it gets another when its children have all
// closed again, and a restart or a replay finds the one posted already.

// storyDoneKey keys the finished comment of a story whose latest move
// into planned is in comment moved (waitItem.Moved).
func storyDoneKey(moved int64) string {
	return strconv.FormatInt(moved, 10)
}

// storyDonePass posts the finished comment on each finished story whose
// item stands (digestCacheOf, digestDoneStands) and has none for its key
// (storyDonePosted), from the story's snapshot held, at no request of its
// own. Iterate calls it after epicClosePass, whether or not the digest is
// on. A story to be read again, as after a command wrote to it, waits for
// that read, as its snapshot may lack the comment. A failed post is the
// pass's error, and the rest carry on: the next pass posts it again.
func (d *Daemon) storyDonePass(ctx context.Context) error {
	var errs []error
	for _, n := range slices.Sorted(maps.Keys(d.digestCache)) {
		s := d.snaps[n]
		if s == nil || s.Closed || d.stale[n] {
			continue
		}
		for _, it := range d.digestCacheOf(n) {
			if it.Kind != waitDone || it.Moved == 0 || storyDonePosted(s, d.Step.AppSlug, storyDoneKey(it.Moved)) {
				continue
			}
			if err := d.storyDonePost(ctx, s, it); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// storyDonePosted reports whether an App comment on s carries the
// finished marker keyed key, edited or not: one someone edited mentioned
// notify all the same when it was posted.
func storyDonePosted(s *github.Snapshot, appSlug, key string) bool {
	return slices.ContainsFunc(s.Comments, func(c github.Comment) bool {
		return slices.ContainsFunc(github.TrustedMarkers(c.Author, c.Body, appSlug), func(m github.Marker) bool {
			return m.Kind == "finished" && m.Fields["key"] == key
		})
	})
}

// storyDonePost posts the finished comment of it on s: its item's lines
// (waitItem.Lines, from waitDoneLines), then the cc line, then its marker.
func (d *Daemon) storyDonePost(ctx context.Context, s *github.Snapshot, it waitItem) error {
	a := d.Step.Applier
	marker, err := github.FormatMarker(github.Marker{Kind: "finished", Fields: map[string]string{"key": storyDoneKey(it.Moved)}})
	if err != nil {
		return fmt.Errorf("say %s/%s#%d is finished: %w", a.Owner, a.Repo, s.Number, err)
	}
	var lines []string
	for _, l := range it.Lines {
		lines = append(lines, l.Text)
	}
	if err := a.comment(ctx, s, join(github.Escape(discCC(strings.Join(lines, " "), a.Notify)), marker)); err != nil {
		return fmt.Errorf("say %s/%s#%d is finished: %w", a.Owner, a.Repo, s.Number, err)
	}
	logr.Infof("%s/%s#%d: every child is closed, so it waits for story verification", a.Owner, a.Repo, s.Number)
	return nil
}
