// Package nodelock is the per-node lock the two loops share, so they never
// write the same node at once (docs/v2/turns.md, Two loops). The work loop
// holds a node for a whole build pass, with a way to cancel it; the
// conversation loop holds one only while it writes.
package nodelock

import "sync"

// Locks holds the locked nodes. The zero value is ready to use.
type Locks struct {
	mu   sync.Mutex
	held map[int]*hold
}

type hold struct {
	cancel func()        // nil unless a build pass holds the node
	done   chan struct{} // closed on Unlock
}

// TryLock locks a node, or reports false when it is locked already. A build
// pass passes the func that cancels it; a short write passes nil.
func (l *Locks) TryLock(number int, cancel func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, busy := l.held[number]; busy {
		return false
	}
	if l.held == nil {
		l.held = map[int]*hold{}
	}
	l.held[number] = &hold{cancel: cancel, done: make(chan struct{})}
	return true
}

// Unlock frees a node. Unlocking a node that isn't locked does nothing.
func (l *Locks) Unlock(number int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h, ok := l.held[number]; ok {
		close(h.done)
		delete(l.held, number)
	}
}

// Building reports whether a build pass holds the node.
func (l *Locks) Building(number int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h, ok := l.held[number]
	return ok && h.cancel != nil
}

// Cancel cancels the build pass that holds the node, if one does, and
// returns once the node is free of it.
func (l *Locks) Cancel(number int) {
	l.mu.Lock()
	h, ok := l.held[number]
	l.mu.Unlock()
	if !ok || h.cancel == nil {
		return
	}
	h.cancel()
	<-h.done
}
