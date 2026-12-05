package daemon

import (
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// storyClosedKey changes with a close below the story, by the parent the
// poll listed or else the snapshot held, or a closed child moved away, but
// not with a close below another parent or below none (#1029).
func TestStoryClosedKey(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	key := d.storyClosedKey(1)
	same := func(why string) {
		t.Helper()
		if got := d.storyClosedKey(1); got != key {
			t.Errorf("%s: the key is %s; want it unchanged, %s", why, got, key)
		}
	}
	changed := func(why string) {
		t.Helper()
		got := d.storyClosedKey(1)
		if got == key {
			t.Errorf("%s: the key is unchanged, %s; want it changed", why, got)
		}
		key = got
	}
	d.closedBelowSet(5, nil, 0)
	same("a close below no parent")
	d.closedBelowSet(6, &github.Snapshot{Number: 6, Parent: 9}, 0)
	same("a close below another parent, by its snapshot")
	d.closedBelowSet(7, nil, 9)
	same("a close below another parent, as listed")
	d.closedBelowSet(2, nil, 1)
	changed("a close below the story, as listed")
	d.closedBelowSet(3, &github.Snapshot{Number: 3, Parent: 1}, 0)
	changed("a close below the story, by its snapshot")
	d.closedBelowSet(3, &github.Snapshot{Number: 3, Parent: 1}, 9)
	changed("a closed child listed below another parent")
	if _, ok := d.closedBelow[5]; ok {
		t.Errorf("closedBelow keeps #5, below no parent: %v", d.closedBelow)
	}
}
