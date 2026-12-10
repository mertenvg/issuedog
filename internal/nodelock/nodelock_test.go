package nodelock

import (
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/is"
)

func TestLocks(t *testing.T) {
	var l Locks
	is.True(t, l.TryLock(1, nil))
	is.False(t, l.TryLock(1, nil), "locked already")
	is.False(t, l.Building(1), "a write is no build")
	l.Cancel(1) // nothing to cancel, so it returns at once
	l.Unlock(1)
	l.Unlock(1)

	cancelled := make(chan struct{})
	is.True(t, l.TryLock(1, func() { close(cancelled) }))
	is.True(t, l.Building(1))
	is.True(t, l.TryLock(2, nil), "another node is free")
	go func() {
		<-cancelled
		time.Sleep(10 * time.Millisecond)
		l.Unlock(1)
	}()
	l.Cancel(1)
	is.False(t, l.Building(1), "Cancel returns once the build let go")
	is.True(t, l.TryLock(1, nil))
}
