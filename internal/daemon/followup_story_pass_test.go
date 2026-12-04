package daemon_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// A story verification's pass with a candidate, on a storyVerifyRig (SPEC
// §7.3, §10.2, §10.3): its follow-up, filed under the story, holds the
// story's verification back while it's open, and once it closes the story
// is due again with a sub-issue list naming it. The pass comment is the
// App's, as the story verifier's apply posts it, so no run is needed.

// storyPassComment is the App's clean pass comment of run on story #1 at
// tip, with its sub-issue list children, and data as its verify-data
// marker's data field.
func storyPassComment(run, tip, children, data string) string {
	return "Story verification passed at `" + tip + "`.\n\n" +
		"<!-- issuedog:story-verify verdict=pass run=" + run + " tip=" + tip + " children=" + children + " -->\n" +
		"<!-- issuedog:verify-data v=1 data=" + data + " -->"
}

// storyPassFinished reports whether the digest lists story #1 as a
// finished story.
func storyPassFinished(t *testing.T, digest string) bool {
	t.Helper()
	if digest == "" {
		t.Fatal("no digest")
	}
	return strings.Contains(digest, "Finished story")
}

// The story's commands run once its tasks close, and the digest lists it
// as finished. Its pass with a candidate files the follow-up, #6, under
// it at intake, and while #6 is open the story isn't due, so no command
// runs, and the digest lists no finished story. Once #6 is closed as not
// planned and its close judged, the commands run again, with a sub-issue
// list naming #6, and the story verifier's followups.md lists #6, so a
// later verification returns it no more.
func TestFollowUpsStoryPassHoldsTheStory(t *testing.T) {
	// Not parallel: it reads the process-wide logr output (logtest.Capture).
	f, v, heads := storyVerifyRig(t, true, "")
	tip := v.storyVerifyCut()
	v.storyVerifyPlanned()
	v.storyVerifyClose(2, 3, 4)
	v.storyVerifyRuns(heads, tip)
	v.storyVerifySettles(heads, "the passes after the story commands ran")
	if !storyPassFinished(t, prMoveDigest(f)) {
		t.Fatalf("the digest =\n%s\nwant the finished story listed", prMoveDigest(f))
	}

	f.AddComment(1, app, storyPassComment("sv1", tip, "2,3,4", candidateData(t, "Log the expiry")))
	v.storyVerifyNone(heads, 3, "with the follow-up open")
	st := f.State()
	if len(st.Issues) < 6 || st.Issues[5].Title != "Log the expiry" || st.Issues[5].Parent != 1 || st.Issues[5].Closed {
		t.Fatalf("issue #6 = %+v; want the open follow-up, under #1", st.Issues[5])
	}
	if pickStage(f, 6) != "stage:intake" {
		t.Errorf("the follow-up is at %s; want intake", pickStage(f, 6))
	}
	if got := storyPassComments(f, "filed"); len(got) != 1 || !strings.Contains(got[0], "children=6 ") {
		t.Errorf("the story's records = %q; want one naming #6", got)
	}
	if got := storyPassComments(f, "addendum"); len(got) != 1 || !strings.Contains(got[0], "the story verifier found on this story's branch") {
		t.Errorf("the story's addenda = %q; want one by the story verifier", got)
	}
	if storyPassFinished(t, prMoveDigest(f)) {
		t.Errorf("the digest =\n%s\nwant no finished story while #6 is open", prMoveDigest(f))
	}

	f.CloseAs(6, "owner", "not_planned")
	stop := logtest.Capture(t, logr.I)
	v.storyVerifyRuns(heads, tip)
	logs := stop()
	if !strings.Contains(logs, "o/r#1: its story commands ran on its branch "+storyVerifyBranch1+"'s tip "+tip) ||
		!strings.Contains(logs, "with its children 2,3,4,6:") {
		t.Errorf("the logs =\n%s\nwant the story commands run with its children 2,3,4,6", logs)
	}

	files, err := daemon.StoryVerifierContext(context.Background(), v.d, ivInput(t, v.d, 1), nil, storyVerifyBranch1, tip)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Follow-up #6", "Title: Log the expiry", "State: closed"} {
		if !strings.Contains(string(files["followups.md"]), want) {
			t.Errorf("followups.md lacks %q:\n%s", want, files["followups.md"])
		}
	}
}

// storyPassComments are the bodies of story #1's comments that carry
// kind's marker.
func storyPassComments(f *githubtest.Fake, kind string) []string {
	return slices.DeleteFunc(closingComments(f, 1, 0), func(body string) bool { return !strings.Contains(body, "<!-- issuedog:"+kind+" ") })
}
