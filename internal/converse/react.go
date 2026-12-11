package converse

import (
	"context"
	"fmt"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
)

// The reactions the daemon puts on a comment Claude is given: 👀 while it
// is being handled, and 👍 once the turn that handled it is written
// (docs/turns.md, Reactions).
const (
	reactEyes     = "eyes"
	reactThumbsUp = "+1"
)

// reactable returns the comment an event is, for a reaction: a comment on
// the node or on its pull request, or with onLine a review comment on a
// line. Nothing else can carry one: a review and a pull request's closing
// have no reactions on GitHub, a 👍 is one already, and the node's body
// has its summary comment to show it was seen.
func reactable(e node.Event) (comment int64, onLine bool, ok bool) {
	format := "c%d"
	switch e.Kind {
	case node.Commented:
	case node.ReviewCommented:
		format, onLine = "l%d", true
	default:
		return 0, false, false
	}
	if _, err := fmt.Sscanf(e.ID, format, &comment); err != nil {
		logr.Errorf("react to %s: %v", e.ID, err)
		return 0, false, false
	}
	return comment, onLine, true
}

// eye puts the daemon's 👀 on each comment among events that it hasn't
// eyed already, so a node a build holds is eyed once and not every pass.
// A reaction that fails is logged and doesn't fail the turn.
func (p *pass) eye(ctx context.Context, events []interpret.Said) {
	for _, e := range events {
		comment, onLine, ok := reactable(e.Event)
		if !ok {
			continue
		}
		if _, ok := p.eyes[e.ID]; ok {
			continue
		}
		id, err := p.Forge.React(ctx, comment, onLine, reactEyes)
		if err != nil {
			logr.Errorf("conversation pass: react 👀 to %s: %v", e.ID, err)
			continue
		}
		if p.eyes == nil {
			p.eyes = map[string]int64{}
		}
		p.eyes[e.ID] = id
	}
}

// handled swaps the daemon's 👀 for its 👍 on each comment among events that
// rec has now seen. One whose 👀 the cache hasn't got, as after a restart,
// has it looked for. A reaction that fails is logged and doesn't fail the
// turn.
func (p *pass) handled(ctx context.Context, rec node.Record, events []interpret.Said) {
	for _, e := range events {
		comment, onLine, ok := reactable(e.Event)
		if !ok || len(rec.Unseen([]node.Event{e.Event})) > 0 {
			continue
		}
		id, ok := p.eyes[e.ID]
		if !ok {
			var err error
			if id, ok, err = p.findEyes(ctx, comment, onLine); err != nil {
				logr.Errorf("conversation pass: find the 👀 on %s: %v", e.ID, err)
			}
		}
		if ok {
			if err := p.Forge.Unreact(ctx, comment, onLine, id); err != nil {
				logr.Errorf("conversation pass: remove the 👀 from %s: %v", e.ID, err)
			}
		}
		delete(p.eyes, e.ID)
		if _, err := p.Forge.React(ctx, comment, onLine, reactThumbsUp); err != nil {
			logr.Errorf("conversation pass: react 👍 to %s: %v", e.ID, err)
		}
	}
}

// findEyes looks for the daemon's own 👀 on a comment. GitHub lists the
// reactions of a comment on a conversation; one on a line is answered with
// the App's 👀 when it is asked to add one it has already, so that one is
// added if it wasn't there, to be removed with the rest.
func (p *pass) findEyes(ctx context.Context, comment int64, onLine bool) (int64, bool, error) {
	if onLine {
		id, err := p.Forge.React(ctx, comment, true, reactEyes)
		return id, err == nil, err
	}
	rs, err := p.Forge.CommentReactions(ctx, comment)
	if err != nil {
		return 0, false, err
	}
	for _, r := range rs {
		if r.Content == reactEyes && r.User.Type == "Bot" && r.User.Login == p.AppSlug+"[bot]" {
			return r.ID, true, nil
		}
	}
	return 0, false, nil
}
