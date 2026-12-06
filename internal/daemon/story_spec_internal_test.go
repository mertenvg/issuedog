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

// SPEC §5's story-verify and story-verify-data lines say the story
// verifier's apply writes them and the daemon reads them, as §9.4 and
// §10.3 do, and while no Stage is registered at planned, that only the
// stage that runs the story verifier isn't built (#1155).
func TestStoryVerifyMarkerSpecBuilt(t *testing.T) {
	t.Parallel()
	spec, err := os.ReadFile(filepath.Join("..", "..", "SPEC.md"))
	if err != nil {
		t.Fatal(err)
	}
	line := func(start string) string {
		t.Helper()
		_, after, ok := strings.Cut(string(spec), "\n"+start)
		if !ok {
			t.Fatalf("SPEC.md has no line starting %q", start)
		}
		l, _, _ := strings.Cut(after, "\n")
		return l
	}
	notBuilt := "Not built yet: the stage that runs the story verifier and posts its comment, phase 4's (section 17)"
	for _, c := range []struct {
		start string
		want  []string
	}{
		{"- `story-verify verdict=", []string{
			"Built: the story verifier's apply renders it, and the daemon reads it for a due story (7.3), the digest's finished story (9.4) and step 1's filing",
			notBuilt,
		}},
		{"- `story-verify-data v=1", []string{
			"Built: the story verifier's apply builds it, and step 1 reads it back to file the findings (10.3)",
			notBuilt,
		}},
	} {
		l := line(c.start)
		for _, bad := range []string{"apply, not built yet", "not written yet"} {
			if strings.Contains(l, bad) {
				t.Errorf("SPEC §5's %s line still says %q: %s", c.start, bad, l)
			}
		}
		for _, want := range c.want {
			if !strings.Contains(l, want) {
				t.Errorf("SPEC §5's %s line lacks %q: %s", c.start, want, l)
			}
		}
	}
	stages, _ := RegisterStages(&Daemon{})
	if _, ok := stages[state.Planned]; ok {
		t.Fatal("a Stage is registered at planned: SPEC §5's story-verify lines should say the story verifier's run is built")
	}
}
