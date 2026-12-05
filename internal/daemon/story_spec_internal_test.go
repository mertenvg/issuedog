package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/state"
)

// SPEC §7.3's built line and §7.5's opening paragraph say what story
// verification does today: its trigger, commands, verdict and the filing of
// its findings and follow-ups are built, and while no Stage is registered at
// planned, the story verifier's run isn't (#1050).
func TestStoryVerificationSpecBuilt(t *testing.T) {
	t.Parallel()
	spec, err := os.ReadFile(filepath.Join("..", "..", "SPEC.md"))
	if err != nil {
		t.Fatal(err)
	}
	line := func(start string) string {
		t.Helper()
		_, after, ok := strings.Cut(string(spec), start)
		if !ok {
			t.Fatalf("SPEC.md has no line starting %q", start)
		}
		l, _, _ := strings.Cut(after, "\n")
		return l
	}
	built73 := line("  - Built: story branches' cut and tip checks")
	open75 := line("Each story gets one branch.")
	for _, want := range []string{
		"story verification's trigger and commands",
		"the story verifier's context files and the check and rendering of its verdict",
		"step 1's filing of a verdict's findings as tasks under the story, and of a pass's candidates as its follow-ups (10.3)",
	} {
		if !strings.Contains(built73, want) {
			t.Errorf("SPEC §7.3's built line lacks %q: %s", want, built73)
		}
	}
	if want := "Built too: story verification's trigger and commands, and the filing of its verdict's findings and a pass's follow-ups"; !strings.Contains(open75, want) {
		t.Errorf("SPEC §7.5's opening lacks %q: %s", want, open75)
	}
	if bad := "Not built yet: story verification,"; strings.Contains(open75, bad) {
		t.Errorf("SPEC §7.5's opening still says %q: %s", bad, open75)
	}
	stages, _ := RegisterStages(&Daemon{})
	if _, ok := stages[state.Planned]; ok {
		t.Fatal("a Stage is registered at planned: SPEC §7.3 and §7.5 should say the story verifier's run is built")
	}
	if want := "Not built yet: the stage that starts the story verifier's run"; !strings.Contains(built73, want) {
		t.Errorf("SPEC §7.3's built line lacks %q: %s", want, built73)
	}
	if want := "Not built yet: the story verifier's run,"; !strings.Contains(open75, want) {
		t.Errorf("SPEC §7.5's opening lacks %q: %s", want, open75)
	}
}
