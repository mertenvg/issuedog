package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// Check decodes and validates the reader's output (readerDecode), and a
// command verdict's line against the comment it read and the issue's stage
// (readerCommand). An error is a failed attempt. A comment gone since is
// left to Apply, which writes nothing for it.
func (rd *Reader) Check(_ context.Context, r Result) error {
	out, err := readerDecode(r.Output)
	if err != nil {
		return err
	}
	c, ok := resultComment(r)
	if !ok || out.Verdict != readerCommandVerdict {
		return nil
	}
	if _, err := readerCommand(out, c.Body, state.Derive(r.S, rd.Daemon.Step.AppSlug, r.Dirt.Has).Stage); err != nil {
		return err
	}
	return nil
}

// resultComment returns the comment r, a reader run's result, read.
func resultComment(r Result) (github.Comment, bool) {
	i := slices.IndexFunc(r.S.Comments, func(c github.Comment) bool { return c.ID == r.Comment })
	if i < 0 {
		return github.Comment{}, false
	}
	return r.S.Comments[i], true
}

// Apply acts on the reading of r.Comment (SPEC §9.2, Plain words). A comment
// gone, dirty or whose author isn't trusted now gets no write. Each write is
// checked first, so a replay finishes what a crash cut short, and a reply,
// which carries the read marker, is skipped once a read marker names the
// comment:
//   - none: the App's 👀, or when the first line opens with a command's
//     name (state.OpensWithCommand), a statement that it read plain words.
//   - ambiguous: one reply asking which of the candidates was meant.
//   - command: as the explicit command would be handled (Step.handle). One
//     that would wait (state.Command.Waits, Step.holdOrderWaits) gets a reply
//     saying so, and is applied later. One that doesn't apply (Step.why)
//     gets the App's 👎 and a reply with the reason. Else a reply saying how
//     to undo or follow it up, then its handler's Apply, unless a cmd
//     marker names the comment already.
func (rd *Reader) Apply(ctx context.Context, a *Applier, r Result) error {
	wrap := func(err error) error {
		return fmt.Errorf("reader apply on #%d, comment %d: %w", r.S.Number, r.Comment, err)
	}
	out, err := readerDecode(r.Output)
	if err != nil {
		return wrap(err)
	}
	st := rd.Daemon.Step
	c, ok := resultComment(r)
	if !ok || r.Dirt.Has(c.ID) {
		logr.Infof("%s/%s#%d: comment %d, the one read, is gone or dirty, so nothing is written", a.Owner, a.Repo, r.S.Number, r.Comment)
		return nil
	}
	trusted, err := st.Trust.Trusted(ctx, c.Author.Login)
	if err != nil {
		return wrap(fmt.Errorf("trust %s: %w", c.Author.Login, err))
	}
	if !trusted || c.Author.Type == "Bot" {
		logr.Infof("%s/%s#%d: comment %d's author %s isn't trusted now, so nothing is written", a.Owner, a.Repo, r.S.Number, c.ID, c.Author.Login)
		return nil
	}
	is := state.Derive(r.S, a.AppSlug, r.Dirt.Has)
	_, read := is.Read[c.ID]
	reply := func(fields map[string]string, text string) error {
		if read {
			return nil
		}
		fields["comment"] = strconv.FormatInt(c.ID, 10)
		marker, err := github.FormatMarker(github.Marker{Kind: "read", Fields: fields})
		if err != nil {
			return wrap(err)
		}
		if err := a.comment(ctx, r.S, join(github.Escape(text), marker)); err != nil {
			return wrap(err)
		}
		return nil
	}
	switch out.Verdict {
	case readerNoneVerdict:
		name, opens := state.OpensWithCommand(c.Body)
		if opens {
			return reply(map[string]string{"as": state.ReadNone}, fmt.Sprintf("I read this as plain words, not as `/%s`, and applied nothing. "+
				"To run a command, post it alone on the first line, such as `/%s`.", name, name))
		}
		mine, err := a.appReactions(ctx, c.ID)
		if err != nil {
			return wrap(err)
		}
		if _, eyes := mine["eyes"]; eyes {
			return nil
		}
		if err := a.markRead(ctx, c.ID); err != nil {
			return wrap(err)
		}
		return nil
	case readerAmbiguousVerdict:
		names := make([]string, len(out.Candidates))
		for i, n := range out.Candidates {
			names[i] = "`/" + n + "`"
		}
		return reply(map[string]string{"as": state.ReadAmbiguous}, fmt.Sprintf("This could mean %s, so I applied nothing. "+
			"Which did you mean? Post the command, or say it in plain words, in a new comment.", readerOr(names)))
	}
	cmd, err := readerCommand(out, c.Body, is.Stage)
	if err != nil {
		return wrap(err)
	}
	fields := map[string]string{"as": cmd.Name, "line": github.EncodeValue(out.Command)}
	if !out.More {
		fields["only"] = "true"
	}
	mine, err := a.appReactions(ctx, c.ID)
	if err != nil {
		return wrap(err)
	}
	if _, acked := mine["+1"]; acked && read {
		// Applied: the 👍 comes last (Handler), after the reply. One with
		// no reply is an answer's 👍 at clarifying or planning (Step.handle).
		return nil
	}
	wait := cmd.Waits(is)
	if !wait {
		if wait, err = st.holdOrderWaits(ctx, r.S, r.Dirt, c, cmd); err != nil {
			return wrap(err)
		}
	}
	if wait {
		return reply(fields, fmt.Sprintf("Read as `%s`. This issue is held, or a hold command before it waits, "+
			"so it waits as a posted `%s` would, and applies once that ends.", out.Command, out.Command))
	}
	// Judged as the command posted, by its line, so that its checks are the
	// explicit one's: not those of a revision request (requestAt).
	posted := c
	posted.Body = out.Command
	why, h, err := st.why(ctx, r.S, r.Dirt, posted, cmd, is.Stage, false)
	if err != nil {
		return wrap(err)
	}
	if _, downed := mine["-1"]; downed && why.Reason == "" {
		why = Rejection{Reason: lost} // 👎'd before a crash, but applies now
	}
	if why.Reason != "" {
		if _, downed := mine["-1"]; !downed {
			if err := a.react(ctx, c.ID, "-1"); err != nil {
				return wrap(err)
			}
		}
		text := fmt.Sprintf("I read this as `%s`, but didn't apply it: %s.", out.Command, why.Reason)
		if !why.Final {
			text += " Post a new comment to try again."
		}
		fields["rejected"] = "true"
		return reply(fields, text)
	}
	if h.Apply == nil {
		logr.Debugf("%s/%s#%d: /%s read in comment %d waits: nothing handles it yet", a.Owner, a.Repo, r.S.Number, cmd.Name, c.ID)
		return nil
	}
	if err := reply(fields, readerApplied(out.Command, cmd.Name)); err != nil {
		return err
	}
	if is.Keys[state.CmdKey(c.ID)] {
		return nil
	}
	if err := h.Apply(ctx, a, Cmd{Command: cmd, Comment: c, S: r.S, Dirt: r.Dirt, Trust: st.Trust}); err != nil {
		return wrap(fmt.Errorf("/%s: %w", cmd.Name, err))
	}
	return nil
}

// readerApplied is the reply to a reading of the command line, named
// name, that applies: what it was read as, and how to undo or follow it up.
func readerApplied(line, name string) string {
	read := fmt.Sprintf("Read as `%s`.", line)
	switch name {
	case "priority", "model", "effort":
		return read + fmt.Sprintf(" Post another `/%s` to change it.", name)
	case "hold":
		return read + " Post `/resume` to end the hold."
	case "resume":
		return read + " Post `/hold` to hold it again."
	case "approve":
		return read + " The revision is approved and the issue moves on; at the next review stage `/revise <notes>` sends it back."
	case "revise":
		return fmt.Sprintf("Read as `%s`, with this whole comment as the notes.", line)
	case "ignore":
		return read + " Post `/track` to bring this issue into the pipeline."
	}
	return read
}

// readerOr joins items as "a or b", or "a, b or c".
func readerOr(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}
