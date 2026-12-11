package workspace

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mertenvg/issuedog/internal/repo"
)

// screenshot is a w×h PNG whose pixel at x, y is at(x, y).
func screenshot(t *testing.T, w, h int, at func(x, y int) color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, at(x, y))
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// page is a screen of 400×250 pixels, 100,000 of them, so one in ten
// thousand is 10.
func page(x, y int) color.NRGBA {
	return color.NRGBA{R: uint8(x % 200), G: uint8(y % 200), B: 120, A: 255}
}

// noisy is page with each channel moved by up to 16 and, at the first n
// pixels of its top row, a pixel unlike page's.
func noisy(n int) func(x, y int) color.NRGBA {
	return func(x, y int) color.NRGBA {
		if y == 0 && x < n {
			return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		}
		c := page(x, y)
		d := uint8((x + y) % 17)
		return color.NRGBA{R: c.R + d, G: c.G + d, B: c.B - d, A: 255}
	}
}

func TestSameScreenshot(t *testing.T) {
	base := screenshot(t, 400, 250, page)
	block := func(x, y int) color.NRGBA {
		if x >= 100 && x < 140 && y >= 100 && y < 120 {
			return color.NRGBA{R: 255, A: 255}
		}
		return page(x, y)
	}
	off17 := func(x, y int) color.NRGBA {
		c := page(x, y)
		return color.NRGBA{R: c.R, G: c.G, B: c.B + 17, A: 255}
	}
	for _, tc := range []struct {
		name string
		b    []byte
		want bool
	}{
		{"identical", screenshot(t, 400, 250, page), true},
		{"noise within 16 everywhere", screenshot(t, 400, 250, noisy(0)), true},
		{"noise and 9 pixels unlike it", screenshot(t, 400, 250, noisy(9)), true},
		{"noise and 10 pixels unlike it", screenshot(t, 400, 250, noisy(10)), false},
		{"a visible block", screenshot(t, 400, 250, block), false},
		{"every pixel 17 off in one channel", screenshot(t, 400, 250, off17), false},
		{"a pixel wider", screenshot(t, 401, 250, page), false},
		{"a pixel shorter", screenshot(t, 400, 249, page), false},
		{"not a PNG", []byte("not a png"), false},
		{"empty", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameScreenshot(base, tc.b); got != tc.want {
				t.Errorf("SameScreenshot(base, %s) = %v, want %v", tc.name, got, tc.want)
			}
			if got := SameScreenshot(tc.b, base); got != tc.want {
				t.Errorf("SameScreenshot(%s, base) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// write writes data at name, under dir, making its dirs.
func write(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCommitScreenshots commits, on a branch whose head has screenshots,
// the one the run changed visibly and the one it added, as one commit by
// the identity given; the one that differs only in noise is restored, and
// nothing else the run changed or staged goes in. A second call, with
// nothing changed, commits nothing.
func TestCommitScreenshots(t *testing.T) {
	t.Parallel()
	w, s := newWorkspace(t)
	ctx := context.Background()
	shots := func(name string) string { return ScreenshotsDir + "/" + name }

	// The branch's head, with three screenshots, made in a run and handed
	// to the bare repo as a build run's commits are.
	if err := w.Prepare(ctx, "r0", Commits{Start: s.second}, nil); err != nil {
		t.Fatal(err)
	}
	base := screenshot(t, 400, 250, page)
	for _, n := range []string{"noise.png", "visible.png", "gone.png"} {
		write(t, w.Dir("r0"), shots(n), base)
	}
	commitIn(t, w.Dir("r0"), "g.txt", "g")
	path, ok := bundleFile(t, w, "r0", s.second)
	if !ok {
		t.Fatal("Bundle of the screenshots' commit = false")
	}
	head, err := repo.New("", w.Bare).FetchBundle(ctx, path, "r0", s.second)
	if err != nil {
		t.Fatal(err)
	}

	if err := w.Prepare(ctx, "r1", Commits{Start: head}, nil); err != nil {
		t.Fatal(err)
	}
	dir := w.Dir("r1")
	write(t, dir, shots("noise.png"), screenshot(t, 400, 250, noisy(3)))
	visible := screenshot(t, 400, 250, noisy(500))
	write(t, dir, shots("visible.png"), visible)
	write(t, dir, shots("new.png"), base)
	if err := os.Remove(filepath.Join(dir, shots("gone.png"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, shots("link.png"))); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "f.txt", []byte("staged"))
	git(t, dir, "add", "f.txt")
	write(t, dir, "g.txt", []byte("changed"))

	committed, err := w.CommitScreenshots(ctx, "r1", head, "issuedog[bot]", "issuedog[bot]@users.noreply.github.com")
	if err != nil || !committed {
		t.Fatalf("CommitScreenshots = %v, %v; want true", committed, err)
	}
	if got := git(t, dir, "rev-parse", "HEAD^"); got != head {
		t.Errorf("the commit's parent is %s, want the start %s", got, head)
	}
	if got := git(t, dir, "log", "-1", "--format=%an <%ae> %cn <%ce> %s"); got != "issuedog[bot] <issuedog[bot]@users.noreply.github.com> issuedog[bot] <issuedog[bot]@users.noreply.github.com> "+ScreenshotsMessage {
		t.Errorf("the commit is %q, want the App's", got)
	}
	want := shots("new.png") + "\n" + shots("visible.png")
	if got := git(t, dir, "show", "--name-only", "--format=", "HEAD"); got != want {
		t.Errorf("the commit changes %q, want %q", got, want)
	}
	if got, err := os.ReadFile(filepath.Join(dir, shots("noise.png"))); err != nil || !bytes.Equal(got, base) {
		t.Errorf("the noisy screenshot wasn't restored to the version at HEAD: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, shots("gone.png"))); err != nil || !bytes.Equal(got, base) {
		t.Errorf("the deleted screenshot wasn't restored to the version at HEAD: %v", err)
	}
	if got := git(t, dir, "show", "HEAD:"+shots("visible.png")); got != strings.TrimSpace(string(visible)) {
		t.Error("the visible change isn't what was committed")
	}
	if got := git(t, dir, "status", "--porcelain", "--untracked-files=all"); got != "M f.txt\n M g.txt\n?? "+shots("link.png") {
		t.Errorf("status after the commit = %q; want f.txt and g.txt changed but not staged, and the symlink untracked", got)
	}

	again := git(t, dir, "rev-parse", "HEAD")
	committed, err = w.CommitScreenshots(ctx, "r1", again, "issuedog[bot]", "issuedog[bot]@users.noreply.github.com")
	if err != nil || committed {
		t.Errorf("CommitScreenshots with nothing changed = %v, %v; want false", committed, err)
	}
	if got := git(t, dir, "rev-parse", "HEAD"); got != again {
		t.Errorf("HEAD moved to %s with nothing to commit", got)
	}
}

// TestCommitScreenshotsWithoutAny commits nothing in a checkout with no
// screenshots dir, or with only screenshots that differ in noise from
// HEAD's, and refuses a checkout whose HEAD isn't the start.
func TestCommitScreenshotsWithoutAny(t *testing.T) {
	t.Parallel()
	w, s := newWorkspace(t)
	ctx := context.Background()
	if err := w.Prepare(ctx, "r1", Commits{Start: s.second}, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.CommitScreenshots(ctx, "r1", s.second, "n", "e@x"); err != nil || ok {
		t.Errorf("CommitScreenshots with no screenshots dir = %v, %v; want false", ok, err)
	}

	moved := commitIn(t, w.Dir("r1"), "h.txt", "h")
	write(t, w.Dir("r1"), ScreenshotsDir+"/start-page.png", screenshot(t, 400, 250, page))
	if ok, err := w.CommitScreenshots(ctx, "r1", s.second, "n", "e@x"); err == nil || ok || !strings.Contains(err.Error(), "not the start") {
		t.Errorf("CommitScreenshots with HEAD moved = %v, %v; want an error that says HEAD isn't the start", ok, err)
	}
	if got := git(t, w.Dir("r1"), "rev-parse", "HEAD"); got != moved {
		t.Errorf("HEAD moved to %s", got)
	}
	for _, id := range []string{"", "../r1", ".r1"} {
		if _, err := w.CommitScreenshots(ctx, id, s.second, "n", "e@x"); err == nil {
			t.Errorf("CommitScreenshots(%q) = no error", id)
		}
	}
	if _, err := w.CommitScreenshots(ctx, "r1", "HEAD", "n", "e@x"); err == nil {
		t.Error("CommitScreenshots of start HEAD = no error")
	}
}
