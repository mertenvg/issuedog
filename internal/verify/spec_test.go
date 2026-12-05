package verify

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSpecCallsRule2sPathsBlocked checks that no sentence in SPEC.md that
// names rule 2 calls the paths it judges protected paths: rule 2 judges
// the blocked paths alone, the workflow files and verify.protected_paths
// (SPEC §6.3), and a review-first path, CODEOWNERS or agent config, passes
// it, so a reader of the hand-off's or the story branch's rules mustn't
// think one fails it.
func TestSpecCallsRule2sPathsBlocked(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "SPEC.md"))
	if err != nil {
		t.Fatal(err)
	}
	protected := regexp.MustCompile(`(?i)protected[ -]paths?\b`)
	for _, line := range strings.Split(string(spec), "\n") {
		for _, sentence := range strings.Split(line, ". ") {
			if strings.Contains(strings.ToLower(sentence), "rule 2") && protected.MatchString(sentence) {
				t.Errorf("SPEC.md says, of rule 2:\n%s\nwant blocked paths, not protected paths", sentence)
			}
		}
	}
}
