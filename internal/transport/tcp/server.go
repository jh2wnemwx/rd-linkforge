// Package tcp is the resolver listener: a line protocol over TCP with which
// other services ask which URL is behind a code.
//
//	PING           -> PONG
//	RESOLVE <code> -> OK <target> | ERR not_found | ERR internal
//	QUIT           -> the server closes the connection
//	anything else  -> ERR bad_request
//
// A line longer than 4096 bytes is answered with ERR line_too_long and the
// connection is closed.
package tcp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/jh2wnemwx/rd-linkforge/internal/link"
	"github.com/jh2wnemwx/rd-linkforge/internal/transport"
)

const (
	maxLineSize        = 4096 // including the newline
	defaultIdleTimeout = 60 * time.Second
	keepAlivePeriod    = 30 * time.Second
)

// ErrStarted is returned by a second Start and by a Start after Shutdown.
var ErrStarted = errors.New("tcp: server was already started")

// Resolver is what the server needs from the application. *link.Service
// satisfies it without an adapter. Implementations must be safe for
// concurrent use: every connection calls Resolve from its own goroutine.
type Resolver interface {
	Resolve(ctx context.Context, code string) (link.Link, error)
}

// Option configures a Server in NewServer. Options are plain values and are
// safe to share between goroutines.
type Option func(*Server)

// WithIdleTimeout sets how long a connection may stay silent. Default 60
// seconds. A value that is not positive is ignored.
func WithIdleTimeout(d time.Duration) Option {
	return func(s *Server) {
		if d > 0 {
			s.idleTimeout = d
		}
	}
}

// WithLogger sets the logger of the server. Default: a logger that discards
// everything. A nil logger is ignored.
func WithLogger(l *slog.Logger) Option {
	return func(s *Server) {
		if l != nil {
			s.logger = l
		}
	}
}

// Server is the TCP resolver. It is safe for concurrent use.
type Server struct {
	addr        string
	resolver    Resolver
	idleTimeout time.Duration
	logger      *slog.Logger

	// mu guards everything below it. Holding it while a connection arms its
	// idle deadline is what stops that deadline from overwriting the wake-up
	// that Shutdown sets.
	mu       sync.Mutex
	started  bool
	closed   bool
	listener net.Listener
	conns    map[net.Conn]struct{}
	ctx      context.Context // parent of every Resolve call
	cancel   context.CancelFunc

	wg   sync.WaitGroup // the accept loop and one per connection
	done chan struct{}  // closed when every goroutine counted by wg has ended
}

var _ transport.Server = (*Server)(nil)

// NewServer returns a server that will listen on addr and answer from r.
func NewServer(addr string, r Resolver, opts ...Option) *Server {
	s := &Server{
		addr:        addr,
		resolver:    r,
		idleTimeout: defaultIdleTimeout,
		logger:      slog.New(slog.DiscardHandler),
		conns:       make(map[net.Conn]struct{}),
		done:        make(chan struct{}),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Start binds the address and accepts connections in the background. ctx is
// the parent of every Resolve call.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closed {
		return ErrStarted
	}

	lc := net.ListenConfig{KeepAlive: keepAlivePeriod}
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("tcp: listen on %s: %w", s.addr, err)
	}

	s.started = true
	s.listener = ln
	s.ctx, s.cancel = context.WithCancel(ctx)

	s.wg.Add(1)
	go s.acceptLoop(ln)
	go func() {
		s.wg.Wait()
		s.cancel()
		close(s.done)
	}()
	return nil
}

// Addr returns the configured address before Start and the bound one after.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.addr
}

// Shutdown stops accepting, wakes the idle connections, lets the commands in
// progress finish and waits for every connection to end. When ctx ends first
// it closes the connections, cancels the pending Resolve calls and returns
// ctx.Err(). It may be called more than once.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		if s.listener != nil {
			_ = s.listener.Close() // the accept loop sees net.ErrClosed and ends
		}
		now := time.Now()
		for c := range s.conns {
			_ = c.SetReadDeadline(now)
		}
	}
	started := s.started
	s.mu.Unlock()

	if !started {
		return nil
	}

	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		for c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
		s.cancel()
		return ctx.Err()
	}
}

func (s *Server) acceptLoop(ln net.Listener) {
	defer s.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				s.logger.Error("accept failed", "err", err)
			}
			return
		}
		if !s.track(conn) {
			_ = conn.Close()
			continue
		}
		go s.serve(conn)
	}
}

// track registers conn and counts its goroutine, unless Shutdown has begun.
// The accept loop still holds its own count, so wg.Add cannot race with
// wg.Wait reaching zero.
func (s *Server) track(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[conn] = struct{}{}
	s.wg.Add(1)
	return true
}

func (s *Server) untrack(conn net.Conn) {
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
	_ = conn.Close()
}

// armDeadline gives conn another idle timeout, or reports false when
// Shutdown has begun and the connection must end instead.
func (s *Server) armDeadline(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	// The write deadline too, so a client that never reads cannot hold the
	// goroutine forever.
	return conn.SetDeadline(time.Now().Add(s.idleTimeout)) == nil
}

func (s *Server) serve(conn net.Conn) {
	defer s.wg.Done()
	defer s.untrack(conn)

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, maxLineSize), maxLineSize)
	for s.armDeadline(conn) {
		if !sc.Scan() {
			if errors.Is(sc.Err(), bufio.ErrTooLong) {
				_ = s.reply(conn, "ERR line_too_long")
			}
			return
		}

		answer, quit := s.handle(sc.Text())
		if quit {
			return
		}
		if err := s.reply(conn, answer); err != nil {
			return
		}
	}
}

func (s *Server) reply(conn net.Conn, answer string) error {
	_, err := io.WriteString(conn, answer+"\n")
	return err
}

// handle answers one command line; quit reports that the client asked to
// close the connection.
func (s *Server) handle(line string) (answer string, quit bool) {
	words := strings.Fields(line)
	switch {
	case len(words) == 1 && words[0] == "PING":
		return "PONG", false
	case len(words) == 1 && words[0] == "QUIT":
		return "", true
	case len(words) == 2 && words[0] == "RESOLVE":
		return s.resolve(words[1]), false
	default:
		return "ERR bad_request", false
	}
}

func (s *Server) resolve(code string) string {
	l, err := s.resolver.Resolve(s.ctx, code)
	switch {
	case err == nil:
		return "OK " + l.Target
	case errors.Is(err, link.ErrNotFound), errors.Is(err, link.ErrExpired):
		return "ERR not_found"
	default:
		s.logger.Error("resolve failed", "code", code, "err", err)
		return "ERR internal"
	}
}
