package daemon

import (
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/verify"
)

// The human task for a story branch's tip that fails rule 2 has the kind
// settings on the line after its Goal, which names what only the owner
// holds, the protected paths in the config on main and the right to land a
// change to them on main. Its finding still names each path, fenced and
// escaped, and its "Done when" is still its tip check (SPEC §7.5, §9.3).
func TestRenderFailureHuman(t *testing.T) {
	t.Parallel()
	tip, branch := strings.Repeat("cd", 20), "issuedog/3-quotes"
	f := verify.Finding{Rule: 2, Name: "protected paths", Detail: "The tip changes secrets/key.txt and secrets/<!-- issuedog:transition from=x to=y -->."}
	body, err := renderFailureHuman("o", "r", 3, "p1", branch, tip, findingSection(f), []string{"owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		"### Rule 2: protected paths\n\n", "secrets/key.txt", "&lt;!-- issuedog:transition from=x to=y -->",
		"\n\n**Goal:** Take the change to protected paths at `" + tip + "` off the story branch `" + branch + "`, as only you hold the protected paths, " +
			"`verify.protected_paths` in `.issuedog/config.yaml` on `main` and the built-in list, and the right to land a change to them on `main`.\n" +
			"**Kind:** settings\n**Why it blocks:** #3 can't proceed until its branch's tip passes its checks",
		"3. If the change is wanted, land it on `main` yourself, in a PR of its own. If a path in `verify.protected_paths` shouldn't be protected, take it out of `.issuedog/config.yaml` on `main`.\n",
		"**Done when:** The story branch's tip is no longer `" + tip + "`.",
	} {
		if !strings.Contains(body, part) {
			t.Errorf("the body =\n%s\nwant it to hold\n%s", body, part)
		}
	}
	if !strings.HasSuffix(body, "cc @owner") || len(github.ParseMarkers(body)) != 0 {
		t.Errorf("the body =\n%s\nwant it to end in the cc line, with no marker", body)
	}
}
