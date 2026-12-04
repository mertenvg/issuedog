package daemon_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// The spec task, which writes recorded keys into SPEC.md as checked live
// (SPEC §16, #999).

// evidenceRecorded adds the App's evidence comment on the digest, issue 1,
// recording squash-tree confirmed, and closer-forbidden and merge-sha-409
// refuted, as evidenceRender writes it, and returns its day.
func evidenceRecorded(t *testing.T, f *githubtest.Fake) string {
	t.Helper()
	f.AddComment(1, app, "First observed of the open items in SPEC.md's section 16:\n\n"+
		"- **Story branches**, `squash-tree`: Confirmed. the squash's tree matched the head's (2026-12-04)\n"+
		"- **Closes and merges**, `closer-forbidden`: Refuted. a 403 named no closer (2026-12-04)\n"+
		"- **Story branches**, `merge-sha-409`: Confirmed (2026-12-04)\n\n"+
		"<!-- issuedog:evidence confirmed=squash-tree,merge-sha-409 refuted=closer-forbidden -->")
	cs, err := f.Client(t).CommentsSince(context.Background(), "o", "r", 1, time.Time{})
	if err != nil || len(cs) == 0 {
		t.Fatalf("comments %v, %v; want the evidence comment", cs, err)
	}
	return cs[len(cs)-1].GetCreatedAt().UTC().Format(time.DateOnly)
}

// With records whose keys main's SPEC.md doesn't show as checked live, one
// docs task is filed at ready, with no parent, whose body gives each
// one's sentence, and whose origin names them; its first move is keyed
// event=espec<first key>. A key section 16 has no sentence for is logged
// and left out. The next pass, and a restart, file none.
func TestEvidenceSpecTaskFiled(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f, o := digestPinned(t), evidenceBugOrigin(t)
	day := evidenceRecorded(t, f)
	d, _ := evidenceDaemon(t, f, o)
	stop := logtest.Capture(t, logr.W)
	digestPass(t, f, d)
	logs := stop()
	tasks := evidenceIssues(f, "spec")
	if len(tasks) != 1 {
		t.Fatalf("spec tasks = %+v; want one", tasks)
	}
	task := tasks[0]
	if want := []string{"priority:p2", "scope:docs", "stage:ready", "type:task"}; !reflect.DeepEqual(task.Labels, want) || task.Parent != 0 {
		t.Errorf("task's labels %q, parent %d; want %q, none", task.Labels, task.Parent, want)
	}
	for _, want := range []string{
		"Observation `squash-tree`: checked live (" + day + ", confirmed): the squash's tree matched the head's.",
		"Observation `closer-forbidden`: checked live (" + day + ", refuted): a 403 named no closer.",
		"replace each key's observation sentence",
		"<!-- issuedog:origin evidence=spec keys=squash-tree,closer-forbidden -->",
	} {
		if !strings.Contains(task.Body, want) {
			t.Errorf("task's body lacks %q:\n%s", want, task.Body)
		}
	}
	if strings.Contains(task.Body, "merge-sha-409") || !strings.Contains(logs, "no sentence for the recorded observation merge-sha-409") {
		t.Errorf("task's body %q, logs %q; want merge-sha-409 logged and left out", task.Body, logs)
	}
	if !evidenceMoved(task, "especsquash-tree") {
		t.Errorf("task's comments = %+v; want its first move keyed event=especsquash-tree", task.Comments)
	}
	digestPass(t, f, d)
	d2, _ := evidenceDaemon(t, f, o)
	iterate(t, d2)
	if got := evidenceIssues(f, "spec"); len(got) != 1 {
		t.Errorf("spec tasks after the next pass and a restart = %+v; want the one", got)
	}
}

// No spec task is filed while one is open, whatever keys it names, nor
// when main's SPEC.md shows each recorded key as checked live.
func TestEvidenceSpecTaskNone(t *testing.T) {
	t.Parallel()
	t.Run("one open", func(t *testing.T) {
		t.Parallel()
		f, o := digestPinned(t), evidenceBugOrigin(t)
		evidenceRecorded(t, f)
		open := f.AddIssue(app, "Write them in", "Old.\n\n<!-- issuedog:origin evidence=spec keys=lease-push-ff -->", "type:task", "stage:ready")
		f.AddComment(open, app, "<!-- issuedog:transition from=intake to=ready event=especlease-push-ff -->")
		d, _ := evidenceDaemon(t, f, o)
		if got := digestPass(t, f, d); len(got) != 0 {
			t.Errorf("writes = %q; want none", got)
		}
	})
	t.Run("checked live", func(t *testing.T) {
		t.Parallel()
		f, o := digestPinned(t), digestNotifyOrigin(t)
		o.commit("SPEC.md", "# Spec\n\n## 16. Open items to confirm\n\n"+
			"- **Story branches.** Observation `squash-tree`: checked live (2026-12-04, confirmed): same.\n"+
			"- **Closes and merges.** Observation `closer-forbidden`: checked live (2026-12-04, refuted): a 403.\n")
		evidenceRecorded(t, f)
		d, _ := evidenceDaemon(t, f, o)
		if got := digestPass(t, f, d); len(got) != 0 {
			t.Errorf("writes = %q; want none", got)
		}
	})
}
