package daemon_test

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/evidence"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
	"github.com/mertenvg/issuedog/internal/logtest"
	"github.com/mertenvg/issuedog/internal/repo"
)

// A client's Observer does nothing until daemon.New wires one recorder
// into it and step 1, so the step's recorder holds what the client
// reports. Run logs the recorder's status before its first pass.
func TestNewWiresEvidence(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := githubtest.New(t, "o/r", "issuedog")
	c := f.Client(t)
	if _, ok := c.Observer.(evidence.Nop); !ok {
		t.Fatalf("a new client's Observer is %T; want evidence.Nop", c.Observer)
	}
	if st := (daemon.Step{}); st.Evidence != nil {
		t.Fatalf("a Step's Evidence is %v; want none", st.Evidence)
	}
	a := &daemon.Applier{Client: c, Owner: "o", Repo: "r", AppSlug: "issuedog"}
	clone := repo.New(filepath.Join(t.TempDir(), "none"), filepath.Join(t.TempDir(), "r.git"))
	d := daemon.New(a, clone, config.Defaults(), nil)
	if d.Step.Evidence == nil || c.Observer != evidence.Observer(d.Step.Evidence) {
		t.Fatalf("client's Observer %v, step's Evidence %v; want one recorder", c.Observer, d.Step.Evidence)
	}
	c.Observer.Observe("squash-tree", true, "same tree")
	if got := d.Step.Evidence.Records(); len(got) != 1 || got[0].Key != "squash-tree" || got[0].Result != evidence.Confirmed {
		t.Errorf("step's records = %+v; want the client's squash-tree confirmed", got)
	}
	stop := logtest.Capture(t, logr.I)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.Run(ctx)
	logs := stop()
	want := "o/r: evidence: 1 of " + strconv.Itoa(len(evidence.Catalogue)) + " items observed; unobserved: sub-issue-removed-graphql, "
	if !strings.Contains(logs, want) || strings.Contains(logs, "squash-tree") {
		t.Errorf("Run logged %q; want %q, without squash-tree", logs, want)
	}
}
