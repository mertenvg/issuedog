package workspace

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"slices"
	"strconv"
	"strings"
)

// ScreenshotsDir is where in a verifier's checkout the screenshots of the
// flows it went through are saved, and where on the leaf's branch they are
// committed (docs/work.md, Screenshots).
const ScreenshotsDir = ".issuedog/screenshots"

// ScreenshotsMessage is the message of the commit CommitScreenshots makes.
const ScreenshotsMessage = "chore: update the verifier's screenshots"

const (
	// screenshotNoise is how far, of 255, a channel of a pixel may differ
	// between two screenshots before that pixel counts as changed.
	screenshotNoise = 16
	// screenshotShare is one over the share of a screenshot's pixels that
	// may change before it counts as changed: one in ten thousand.
	screenshotShare = 10_000
	// maxScreenshotPixels and maxScreenshotBytes bound what is decoded and
	// read into the daemon's memory: a screenshot is 1280×720, and a file
	// over either bound counts as changed.
	maxScreenshotPixels = 1 << 25
	maxScreenshotBytes  = 64 << 20
)

// SameScreenshot reports whether two PNGs show the same screen: they are
// the same size, and fewer than one pixel in ten thousand differs by more
// than 16 of 255 in any channel, so what differs is rendering noise. Bytes
// that aren't a PNG, or one too big to decode, count as different.
func SameScreenshot(a, b []byte) bool {
	ia, ok := decodeScreenshot(a)
	if !ok {
		return false
	}
	ib, ok := decodeScreenshot(b)
	if !ok {
		return false
	}
	ra, rb := ia.Bounds(), ib.Bounds()
	if ra.Dx() != rb.Dx() || ra.Dy() != rb.Dy() {
		return false
	}
	changed := 0
	for y := range ra.Dy() {
		for x := range ra.Dx() {
			if pixelChanged(ia.At(ra.Min.X+x, ra.Min.Y+y), ib.At(rb.Min.X+x, rb.Min.Y+y)) {
				changed++
			}
		}
	}
	return changed == 0 || changed*screenshotShare < ra.Dx()*ra.Dy()
}

// decodeScreenshot decodes a PNG whose size is within maxScreenshotPixels,
// reading its header first so a huge one isn't allocated.
func decodeScreenshot(data []byte) (image.Image, bool) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width*cfg.Height > maxScreenshotPixels {
		return nil, false
	}
	img, err := png.Decode(bytes.NewReader(data))
	return img, err == nil
}

// pixelChanged reports whether any channel of two pixels differs by more
// than screenshotNoise, in 8 bits.
func pixelChanged(a, b interface{ RGBA() (r, g, b, a uint32) }) bool {
	r1, g1, b1, a1 := a.RGBA()
	r2, g2, b2, a2 := b.RGBA()
	for _, d := range [][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}, {a1, a2}} {
		x, y := int(d[0]>>8), int(d[1]>>8)
		if x-y > screenshotNoise || y-x > screenshotNoise {
			return true
		}
	}
	return false
}

// CommitScreenshots commits what the run changed under ScreenshotsDir in
// its checkout, as one commit by name and email on its HEAD, which must
// still be start, and reports whether it made one (docs/work.md,
// Screenshots). A screenshot SameScreenshot finds the same as its version
// at HEAD is restored to that version and left out, as is anything but a
// regular file, and a deletion. Nothing outside ScreenshotsDir goes in the
// commit, whatever the run staged. Like Bundle, it runs git as agent, so
// the daemon never opens a path agent controls, and reads the commits as
// they were made (asCommitted); paths are taken literally.
func (w *Workspace) CommitScreenshots(ctx context.Context, runID, start, name, email string) (bool, error) {
	if !validName(runID) {
		return false, fmt.Errorf("commit the screenshots: invalid run ID %q", runID)
	}
	if !shaPattern.MatchString(start) {
		return false, fmt.Errorf("commit the screenshots of run %s: invalid start SHA %q", runID, start)
	}
	committed, err := w.commitScreenshots(ctx, w.Dir(runID), start, name, email)
	if err != nil {
		return false, fmt.Errorf("commit the screenshots of run %s: %w", runID, err)
	}
	return committed, nil
}

func (w *Workspace) commitScreenshots(ctx context.Context, dir, start, name, email string) (bool, error) {
	env := append(slices.Clone(asCommitted), "GIT_LITERAL_PATHSPECS=1")
	git := func(out io.Writer, args ...string) error {
		return w.gitTo(ctx, out, env, append([]string{"-C", dir}, args...)...)
	}
	var head bytes.Buffer
	if err := git(&head, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		return false, fmt.Errorf("read HEAD: %w", err)
	}
	if got := strings.TrimSpace(head.String()); got != start {
		return false, fmt.Errorf("HEAD is %s, not the start %s", got, start)
	}
	// The index is HEAD's again, so only what is staged below is committed.
	if err := git(nil, "reset", "--quiet"); err != nil {
		return false, err
	}
	// git add of a dir that doesn't exist fails, so the changed files are
	// listed first.
	var listed bytes.Buffer
	if err := git(&listed, "ls-files", "-z", "--others", "--modified", "--exclude-standard", "--", ScreenshotsDir); err != nil {
		return false, err
	}
	paths := slices.Compact(slices.Sorted(slices.Values(nulSplit(listed.Bytes()))))
	if len(paths) == 0 {
		return false, nil
	}
	if err := git(nil, append([]string{"add", "--"}, paths...)...); err != nil {
		return false, err
	}
	var raw bytes.Buffer
	if err := git(&raw, "diff", "--cached", "--raw", "-z", "--no-renames", "--no-abbrev", "HEAD", "--", ScreenshotsDir); err != nil {
		return false, err
	}
	changes, err := parseRaw(raw.Bytes())
	if err != nil {
		return false, err
	}
	var restore, unstage []string
	kept := 0
	for _, c := range changes {
		keep := regular(c.newMode)
		if keep && c.status == "M" {
			same, err := sameBlobs(git, c.oldSHA, c.newSHA)
			if err != nil {
				return false, err
			}
			keep = !same
		}
		switch {
		case keep:
			kept++
		case c.oldMode != "000000":
			restore = append(restore, c.path)
		default:
			unstage = append(unstage, c.path)
		}
	}
	if len(restore) > 0 {
		if err := git(nil, append([]string{"checkout", "--quiet", "HEAD", "--"}, restore...)...); err != nil {
			return false, err
		}
	}
	if len(unstage) > 0 {
		if err := git(nil, append([]string{"rm", "--cached", "--quiet", "--"}, unstage...)...); err != nil {
			return false, err
		}
	}
	if kept == 0 {
		return false, nil
	}
	// The commit is of the index, which differs from HEAD only under
	// ScreenshotsDir; no hook or signing the checkout's config asks for runs.
	env = append(env, "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	if err := git(nil, "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgSign=false",
		"commit", "--quiet", "--no-verify", "-m", ScreenshotsMessage); err != nil {
		return false, err
	}
	return true, nil
}

// sameBlobs reports whether two blobs are the same screenshot. A blob over
// maxScreenshotBytes isn't read, and counts as different.
func sameBlobs(git func(io.Writer, ...string) error, a, b string) (bool, error) {
	var blobs [2][]byte
	for i, sha := range []string{a, b} {
		var size bytes.Buffer
		if err := git(&size, "cat-file", "-s", sha); err != nil {
			return false, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(size.String()))
		if err != nil {
			return false, fmt.Errorf("the size of %s: %w", sha, err)
		}
		if n > maxScreenshotBytes {
			return false, nil
		}
		var blob bytes.Buffer
		if err := git(&blob, "cat-file", "blob", sha); err != nil {
			return false, err
		}
		blobs[i] = blob.Bytes()
	}
	return SameScreenshot(blobs[0], blobs[1]), nil
}

// rawChange is one path of git diff --raw.
type rawChange struct {
	oldMode, newMode, oldSHA, newSHA, status, path string
}

// parseRaw reads git diff --raw -z --no-renames: each change is a header,
// ":<old mode> <new mode> <old sha> <new sha> <status>", then its path.
func parseRaw(out []byte) ([]rawChange, error) {
	fields := nulSplit(out)
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("read git diff --raw: %q", out)
	}
	var changes []rawChange
	for i := 0; i < len(fields); i += 2 {
		h := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(h) != 5 || !strings.HasPrefix(fields[i], ":") {
			return nil, fmt.Errorf("read git diff --raw: bad header %q", fields[i])
		}
		changes = append(changes, rawChange{oldMode: h[0], newMode: h[1], oldSHA: h[2], newSHA: h[3], status: h[4], path: fields[i+1]})
	}
	return changes, nil
}

// regular reports whether a git mode is a regular file's.
func regular(mode string) bool { return mode == "100644" || mode == "100755" }

// nulSplit splits NUL-terminated fields.
func nulSplit(out []byte) []string {
	var fields []string
	for f := range strings.SplitSeq(string(out), "\x00") {
		if f != "" {
			fields = append(fields, f)
		}
	}
	return fields
}
