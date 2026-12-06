package daemon_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/daemon"
	"github.com/mertenvg/issuedog/internal/github/githubtest"
)

// The digest's spend line and the spending ceiling's item (SPEC §9.4).

// digestSpendItem is the spending ceiling's item heading, first on the
// digest, #1.
const digestSpendItem = "### 1. #1: Monthly spending ceiling reached\n\n**Spending ceiling**, priority p2\n\n"

// digestSpendOrigin is newOrigin with notify set to owner and the spending
// ceiling at usd, on main.
func digestSpendOrigin(t testing.TB, usd string) *origin {
	t.Helper()
	o := newOrigin(t)
	digestSpendCeiling(o, usd)
	return o
}

// digestSpendCeiling commits the config with the spending ceiling at usd to
// o's main, or with none for "".
func digestSpendCeiling(o *origin, usd string) {
	cfg := "types: labels\nnotify: [owner]\n"
	if usd != "" {
		cfg += "spending:\n  monthly_ceiling_usd: " + usd + "\n"
	}
	o.commit(config.Path, cfg)
}

// digestSpendDaemon is digestDaemon with the spend record at path.
func digestSpendDaemon(t testing.TB, f *githubtest.Fake, o *origin, path string) *daemon.Daemon {
	t.Helper()
	d := digestDaemon(t, f, o, nil)
	d.Spend = &daemon.Spend{Path: path}
	return d
}

// digestSpent writes a spend record of month's total usd at a new path, and
// returns it.
func digestSpent(t testing.TB, month string, usd float64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spend.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"month":%q,"total_usd":%g,"last_run":"r0"}`, month, usd)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// digestSpendNews is the digest-new comments on the digest.
func digestSpendNews(f *githubtest.Fake) []string {
	var news []string
	for _, c := range digestComments(f, 1) {
		if strings.Contains(c, "<!-- issuedog:digest-new ") {
			news = append(news, c)
		}
	}
	return news
}

// Below the ceiling, the body has the month's spend line under its pin
// note, if any, and no item; with no ceiling the line says none is set.
func TestDigestSpendBelow(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	d := digestSpendDaemon(t, f, digestSpendOrigin(t, "10"), digestSpent(t, "2026-01", 9.5))
	iterate(t, d)
	if body, want := f.State().Issues[0].Body, "Spend this month, UTC: $9.50 of the $10.00 ceiling.\n\n"+digestList; body != want {
		t.Errorf("body = %q; want %q", body, want)
	}
	f = digestPinned(t)
	iterate(t, digestSpendDaemon(t, f, digestSpendOrigin(t, ""), digestSpent(t, "2026-01", 3)))
	if body, want := f.State().Issues[0].Body, "Spend this month, UTC: $3.00; no ceiling is set.\n\n"+digestList; body != want {
		t.Errorf("with no ceiling, body = %q; want %q", body, want)
	}
	if news := digestSpendNews(f); len(news) != 0 {
		t.Errorf("announcements %q; want none", news)
	}
}

// With no spend record, the body has no spend line.
func TestDigestSpendNone(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	iterate(t, digestDaemon(t, f, digestSpendOrigin(t, "10"), nil))
	if body := f.State().Issues[0].Body; body != digestList {
		t.Errorf("body = %q; want %q, with no spend line", body, digestList)
	}
}

// A spend record that can't be read gives a spend line with no figure,
// rather than $0.00, until a pass reads it.
func TestDigestSpendUnread(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "spend.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := digestPinned(t)
	o := digestSpendOrigin(t, "10")
	d := digestSpendDaemon(t, f, o, path)
	iterate(t, d)
	if body, want := f.State().Issues[0].Body, "Spend this month, UTC: unknown, as the spend record can't be read; the ceiling is $10.00.\n\n"+digestList; body != want {
		t.Errorf("body = %q; want %q", body, want)
	}
	digestSpendCeiling(o, "")
	iterate(t, d)
	if body, want := f.State().Issues[0].Body, "Spend this month, UTC: unknown, as the spend record can't be read; no ceiling is set.\n\n"+digestList; body != want {
		t.Errorf("with no ceiling, body = %q; want %q", body, want)
	}
	if err := os.WriteFile(path, []byte(`{"month":"2026-01","total_usd":4,"last_run":"r0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	iterate(t, d)
	if body, want := f.State().Issues[0].Body, "Spend this month, UTC: $4.00; no ceiling is set.\n\n"+digestList; body != want {
		t.Errorf("once read, body = %q; want %q", body, want)
	}
}

// The spending ceiling's item: at the ceiling it's listed first, above an
// item that unblocks more, and announced once with the mention. A later
// pass, a fresh daemon, a ceiling raised and lowered again in the month
// announce nothing more, and the item goes while the spend is below the
// ceiling. The next month has no item and a $0.00 spend line till it
// reaches the ceiling, which posts one new announcement. Nobody is ever
// assigned to the digest.
func TestDigestSpendCeiling(t *testing.T) {
	t.Parallel()
	f := digestPinned(t)
	n := digestError(f, "Broken", "5")
	f.SetBlockedBy(f.AddIssue("owner", "Blocked", ""), n)
	o := digestSpendOrigin(t, "10")
	path := digestSpent(t, "2026-01", 10)
	d := digestSpendDaemon(t, f, o, path)
	iterate(t, d)
	body := f.State().Issues[0].Body
	link := "https://github.com/o/r/blob/main/.issuedog/config.yaml"
	want := "Spend this month, UTC: $10.00 of the $10.00 ceiling.\n\n2 items wait on you, the ones that unblock the most first.\n\n" + digestSpendItem +
		"- This UTC month's spend, $10.00, has reached the spending ceiling of $10.00.\n" +
		"- No new stage run, tip check or story verification starts. Polling, commands, reactions and pull request reconciliation go on.\n" +
		"- Runs resume on the first pass after 2026-02-01T00:00:00Z, when the next UTC month starts.\n" +
		"- Raise or remove `spending.monthly_ceiling_usd` in the config file on main, linked below, to resume them sooner.\n" +
		"- Answer here: " + link + "\n\n" +
		fmt.Sprintf("### 2. #%d: Broken\n\n**State error**, priority p2, unblocks 2 open issues (itself included)", n)
	if !strings.HasPrefix(body, want) {
		t.Fatalf("body = %q; want it to start %q", body, want)
	}
	news := digestSpendNews(f)
	if len(news) != 1 || !strings.Contains(news[0], "- **Spending ceiling** on #1: Monthly spending ceiling reached. Answer here: "+link) ||
		!strings.Contains(news[0], "\n\ncc @owner\n\n") || !strings.Contains(news[0], "spend-2026-01") {
		t.Fatalf("announcements %q; want one, of spend-2026-01, with the cc line", news)
	}
	check := func(what string, item bool, line string) {
		t.Helper()
		body := f.State().Issues[0].Body
		if strings.Contains(body, digestSpendItem) != item || !strings.HasPrefix(body, line+"\n\n") {
			t.Errorf("%s: body = %q; want the line %q and the item %t", what, body, line, item)
		}
		if news := digestSpendNews(f); len(news) != 1 {
			t.Errorf("%s: %d announcements; want the one", what, len(news))
		}
		if is := f.State().Issues[0]; len(is.Assignees) != 0 {
			t.Errorf("%s: the digest is assigned %v; want nobody", what, is.Assignees)
		}
	}
	at := "Spend this month, UTC: $10.00 of the $10.00 ceiling."
	if w := digestPass(t, f, d); len(w) != 0 {
		t.Errorf("a later pass wrote %q; want nothing, as neither the spend line nor the items changed", w)
	}
	check("a later pass", true, at)
	iterate(t, digestSpendDaemon(t, f, o, path))
	check("a fresh daemon", true, at)
	digestSpendCeiling(o, "20")
	iterate(t, d)
	check("the ceiling raised", false, "Spend this month, UTC: $10.00 of the $20.00 ceiling.")
	digestSpendCeiling(o, "")
	iterate(t, d)
	check("the ceiling removed", false, "Spend this month, UTC: $10.00; no ceiling is set.")
	digestSpendCeiling(o, "5")
	iterate(t, d)
	check("the ceiling lowered again", true, "Spend this month, UTC: $10.00 of the $5.00 ceiling.")

	f.Advance(31 * 24 * time.Hour) // into February
	iterate(t, d)
	check("the next month", false, "Spend this month, UTC: $0.00 of the $5.00 ceiling.")
	if err := d.Spend.Add(d.Step.Client.Now(), "r1", 5); err != nil {
		t.Fatal(err)
	}
	iterate(t, d)
	body = f.State().Issues[0].Body
	if !strings.HasPrefix(body, "Spend this month, UTC: $5.00 of the $5.00 ceiling.\n\n2 items wait on you, the ones that unblock the most first.\n\n"+digestSpendItem) ||
		!strings.Contains(body, "on the first pass after 2026-03-01T00:00:00Z") {
		t.Errorf("the ceiling reached in February: body = %q; want the item first, resuming in March", body)
	}
	news = digestSpendNews(f)
	if len(news) != 2 || !strings.Contains(news[1], "spend-2026-02") || !strings.Contains(news[1], "cc @owner") {
		t.Errorf("announcements %q; want a second, of spend-2026-02", news)
	}
	iterate(t, d)
	if got := digestSpendNews(f); len(got) != 2 {
		t.Errorf("%d announcements after another pass; want 2", len(got))
	}
}
