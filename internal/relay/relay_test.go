package relay

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// echoServer accepts connections and echoes back whatever it reads, until
// the test ends.
func echoServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Errorf("close the echo listener: %v", err)
		}
		wg.Wait()
	})
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				_, _ = io.Copy(c, c)
				_ = c.Close()
			})
		}
	})
	return l.Addr().String()
}

// fakeSet is a Set whose relays listen on free ports in place of the
// entries' own, and whose dials go to upstream[entry], or fail when there
// is none.
type fakeSet struct {
	*Set
	mu        sync.Mutex
	listeners map[int]net.Listener // by the entry's port
	listens   map[int]int          // listen calls by the entry's port
	upstream  map[string]string    // by entry
	dials     atomic.Int32
}

func newFakeSet(t *testing.T) *fakeSet {
	t.Helper()
	f := &fakeSet{Set: New(), listeners: map[int]net.Listener{}, listens: map[int]int{}, upstream: map[string]string{}}
	f.listen = func(port int) (net.Listener, error) {
		l, err := Listen(0)
		if err == nil {
			f.mu.Lock()
			f.listeners[port] = l
			f.listens[port]++
			f.mu.Unlock()
		}
		return l, err
	}
	f.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		f.dials.Add(1)
		f.mu.Lock()
		to, ok := f.upstream[addr]
		f.mu.Unlock()
		if !ok {
			return nil, errors.New("no such host " + addr)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, to)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("close the relays: %v", err)
		}
	})
	return f
}

// addr is where the relay for an entry on port listens.
func (f *fakeSet) addr(t *testing.T, port int) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.listeners[port]
	if !ok {
		t.Fatalf("no relay listened for port %d", port)
	}
	return l.Addr().String()
}

// closed reports whether the relay listener for port is closed.
func (f *fakeSet) closed(port int) bool {
	f.mu.Lock()
	l := f.listeners[port]
	f.mu.Unlock()
	return errors.Is(l.Close(), net.ErrClosed)
}

func (f *fakeSet) entries() []config.Service {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sorted()
}

// dial connects to addr and returns the connection, which the test's
// cleanup closes.
func dial(t *testing.T, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return c, bufio.NewReader(c)
}

// echoes checks that a line sent on c comes back.
func echoes(t *testing.T, c net.Conn, br *bufio.Reader, line string) {
	t.Helper()
	if _, err := io.WriteString(c, line+"\n"); err != nil {
		t.Fatal(err)
	}
	got, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("reading the echo of %q: %v", line, err)
	}
	is.Equal(t, line+"\n", got)
}

var (
	db    = config.Service{Host: "db", Port: 5432}
	cache = config.Service{Host: "cache", Port: 6379}
	mail  = config.Service{Host: "mail", Port: 25}
)

func TestApply(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := newFakeSet(t)
	stop := logtest.Capture(t, logr.All)
	f.Apply([]config.Service{db, cache})
	is.Equal(t, []config.Service{db, cache}, f.entries(), "a relay for each entry")
	dbAddr := f.addr(t, 5432)

	f.Apply([]config.Service{cache, mail})
	is.Equal(t, []config.Service{mail, cache}, f.entries(), "the one gone closed, the new one opened")
	is.True(t, f.closed(5432), "the listener of the entry gone is closed")
	is.Equal(t, 1, f.listens[6379], "the entry kept keeps its listener")
	is.Equal(t, 1, f.listens[25])

	f.Apply([]config.Service{cache, mail})
	is.Equal(t, 1, f.listens[6379], "an unchanged list opens nothing")
	is.Equal(t, 1, f.listens[25])

	moved := config.Service{Host: "db2", Port: 6379}
	f.Apply([]config.Service{moved})
	is.Equal(t, []config.Service{moved}, f.entries(), "an entry on a port another had takes it")
	is.Equal(t, 2, f.listens[6379])

	f.Apply(nil)
	is.Len(t, 0, f.entries(), "an empty list relays nothing")
	is.Equal(t, int32(0), f.dials.Load(), "opening a relay dials nothing")
	logs := stop()
	for _, want := range []string{
		"relaying " + dbAddr + " to db:5432", "stopped relaying " + dbAddr + " to db:5432",
		"to cache:6379", "to mail:25", "to db2:6379",
	} {
		is.Contains(t, logs, want)
	}
}

func TestClose(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := newFakeSet(t)
	f.Apply([]config.Service{db, cache})
	stop := logtest.Capture(t, logr.All)
	is.NoErr(t, f.Close())
	logs := stop()
	is.Len(t, 0, f.entries())
	is.True(t, f.closed(5432) && f.closed(6379), "every listener is closed")
	is.Contains(t, logs, "stopped relaying "+f.listeners[5432].Addr().String()+" to db:5432")
	is.Contains(t, logs, "to cache:6379")
	is.NoErr(t, f.Close(), "a second close has nothing to close")
}

// A relay dials its service when a connection comes, so a service that
// starts after the relay opened is reached.
func TestForwardsToServiceStartedLater(t *testing.T) {
	f := newFakeSet(t)
	f.Apply([]config.Service{db})
	is.Equal(t, int32(0), f.dials.Load())
	f.mu.Lock()
	f.upstream["db:5432"] = echoServer(t)
	f.mu.Unlock()

	c, br := dial(t, f.addr(t, 5432))
	echoes(t, c, br, "ping")
	echoes(t, c, br, "pong")
	is.Equal(t, int32(1), f.dials.Load(), "one dial for the connection")
	c2, br2 := dial(t, f.addr(t, 5432))
	echoes(t, c2, br2, "again")
	is.Equal(t, int32(2), f.dials.Load(), "one dial for each connection")
}

// Closing a relay leaves its open connections running until either side
// closes.
func TestStoppedRelayKeepsConnections(t *testing.T) {
	f := newFakeSet(t)
	f.upstream["db:5432"] = echoServer(t)
	f.Apply([]config.Service{db})
	c, br := dial(t, f.addr(t, 5432))
	echoes(t, c, br, "before")
	f.Apply(nil)
	is.True(t, f.closed(5432))
	echoes(t, c, br, "after")
	is.NoErr(t, f.Close())
	echoes(t, c, br, "after close")
}

func TestDialFails(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	f := newFakeSet(t)
	f.Apply([]config.Service{db})
	stop := logtest.Capture(t, logr.W)
	c, br := dial(t, f.addr(t, 5432))
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Errorf("read %v, want EOF: the relay closes a connection it can't forward", err)
	}
	_ = c.Close()
	logr.Wait()
	logs := stop()
	is.Contains(t, logs, "relay db:5432: can't reach it, so the connection from")
	is.Contains(t, logs, "no such host db:5432")

	// The relay stays, and the next connection is dialed again.
	f.mu.Lock()
	f.upstream["db:5432"] = echoServer(t)
	f.mu.Unlock()
	c, br = dial(t, f.addr(t, 5432))
	echoes(t, c, br, "up now")
	is.Equal(t, int32(2), f.dials.Load())
}

// A port that can't be bound is a warning naming the entry, and the next
// Apply tries it again.
func TestApplyRetriesBusyPort(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	busy, err := Listen(0)
	is.NoErr(t, err)
	port := busy.Addr().(*net.TCPAddr).Port
	svc := config.Service{Host: "localhost", Port: port}
	s := New()
	t.Cleanup(func() { _ = s.Close() })
	stop := logtest.Capture(t, logr.W)
	s.Apply([]config.Service{svc})
	logs := stop()
	is.Contains(t, logs, "relay localhost:"+strconv.Itoa(port)+": can't listen on port "+strconv.Itoa(port)+", so it is tried again on the next pass")
	s.mu.Lock()
	is.Len(t, 0, s.open, "no relay for a port that can't be bound")
	s.mu.Unlock()

	// The port is freed, and an echo server takes another for the
	// relay to reach; the relay dials localhost on the entry's port, so the
	// dial goes to the echo server through the test's dial.
	is.NoErr(t, busy.Close())
	echo := echoServer(t)
	s.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		is.Equal(t, svc.String(), addr)
		var d net.Dialer
		return d.DialContext(ctx, network, echo)
	}
	stop = logtest.Capture(t, logr.All)
	s.Apply([]config.Service{svc})
	logs = stop()
	is.Contains(t, logs, "relaying 127.0.0.1:"+strconv.Itoa(port)+" to localhost:"+strconv.Itoa(port))
	c, br := dial(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	echoes(t, c, br, "bound now")
}

func TestListenLoopbackOnly(t *testing.T) {
	l, err := Listen(0)
	is.NoErr(t, err)
	defer func() { is.NoErr(t, l.Close()) }()
	addr := l.Addr().(*net.TCPAddr)
	is.True(t, addr.IP.Equal(net.IPv4(127, 0, 0, 1)), "listening on", addr.IP, "want 127.0.0.1")
}
