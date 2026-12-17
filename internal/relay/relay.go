// Package relay is the daemon's relays of the services in network.services:
// for each entry, a listener on 127.0.0.1 at the entry's port, which agent
// may reach, since the firewall doesn't filter loopback, and which forwards
// each connection to the entry's host and port on the daemon's network
// (docs/running.md).
package relay

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/egress"
)

const dialTimeout = 10 * time.Second

// acceptRetry is how long a relay waits after an accept fails for another
// reason than its listener closing, such as too many open files.
const acceptRetry = time.Second

// Set is the relays the daemon has, one listener per entry. Apply makes
// them match the config, and Close closes them all. Its methods are safe to
// call from more than one goroutine.
type Set struct {
	listen func(port int) (net.Listener, error)
	dial   func(ctx context.Context, network, addr string) (net.Conn, error)

	mu   sync.Mutex
	open map[config.Service]net.Listener
}

// New returns a Set with no relays, which listens with Listen and dials each
// host when a connection comes.
func New() *Set {
	d := &net.Dialer{Timeout: dialTimeout}
	return &Set{listen: Listen, dial: d.DialContext}
}

// Listen opens a listener on 127.0.0.1 at port.
func Listen(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

// Apply makes the relays match services: it closes the listener of each
// entry no longer listed, which leaves the connections it accepted open
// until either side closes, keeps the relay of each entry it has, and opens
// one for each it has none for. A port that can't be bound is a warning
// naming the entry, and that entry is tried again on the next call.
func (s *Set) Apply(services []config.Service) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = map[config.Service]net.Listener{}
	}
	// The ones gone first, so an entry that moved to another host can take
	// its port back.
	for _, svc := range s.sorted() {
		if !slices.Contains(services, svc) {
			if err := s.stop(svc); err != nil {
				logr.Warnf("%v", err)
			}
		}
	}
	for _, svc := range services {
		if _, ok := s.open[svc]; ok {
			continue
		}
		l, err := s.listen(svc.Port)
		if err != nil {
			logr.Warnf("relay %s: can't listen on port %d, so it is tried again on the next pass: %v", svc, svc.Port, err)
			continue
		}
		s.open[svc] = l
		logr.Infof("relaying %s to %s", l.Addr(), svc)
		go s.serve(svc, l)
	}
}

// Close closes every relay's listener. Connections a relay accepted stay
// open until either side closes.
func (s *Set) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for _, svc := range s.sorted() {
		errs = append(errs, s.stop(svc))
	}
	return errors.Join(errs...)
}

// sorted is the entries with a relay, by port, so the logs list them in one
// order.
func (s *Set) sorted() []config.Service {
	return slices.SortedFunc(maps.Keys(s.open), func(a, b config.Service) int { return a.Port - b.Port })
}

// stop closes svc's listener and forgets it. The caller holds s.mu.
func (s *Set) stop(svc config.Service) error {
	l := s.open[svc]
	delete(s.open, svc)
	addr := l.Addr()
	if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("relay %s: closing its listener on %s: %w", svc, addr, err)
	}
	logr.Infof("stopped relaying %s to %s", addr, svc)
	return nil
}

// serve forwards each connection l accepts until l is closed.
func (s *Set) serve(svc config.Service, l net.Listener) {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			logr.Warnf("relay %s: accepting a connection: %v", svc, err)
			time.Sleep(acceptRetry)
			continue
		}
		go s.forward(svc, c)
	}
}

// forward dials svc, resolving its host now, so a service that started or
// moved since the relay opened is reached, and copies both ways until
// either side closes. A failed dial closes the client.
func (s *Set) forward(svc config.Service, client net.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	upstream, err := s.dial(ctx, "tcp", svc.String())
	cancel()
	if err != nil {
		logr.Warnf("relay %s: can't reach it, so the connection from %s is closed: %v", svc, client.RemoteAddr(), err)
		if err := client.Close(); err != nil {
			logr.Warnf("relay %s: closing the connection from %s: %v", svc, client.RemoteAddr(), err)
		}
		return
	}
	egress.Tunnel(svc.String(), client, client, upstream)
}
