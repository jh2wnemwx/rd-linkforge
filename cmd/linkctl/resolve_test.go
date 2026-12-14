package main

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jh2wnemwx/rd-linkforge/internal/link"
	"github.com/jh2wnemwx/rd-linkforge/internal/transport/tcp"
)

// fakeResolver knows one code.
type fakeResolver struct{}

func (fakeResolver) Resolve(_ context.Context, code string) (link.Link, error) {
	if code == "abc" {
		return link.Link{Code: "abc", Target: "https://example.com/a"}, nil
	}
	return link.Link{}, link.ErrNotFound
}

// startResolver runs a real resolver on a free port until the test ends.
func startResolver(t *testing.T) string {
	t.Helper()
	srv := tcp.NewServer("127.0.0.1:0", fakeResolver{})
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return srv.Addr()
}

// startSilentServer accepts connections and never answers, until the test ends.
func startSilentServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
		wg    sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return // the listener was closed by the cleanup
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
		for _, c := range conns {
			c.Close()
		}
	})
	return ln.Addr().String()
}

func TestResolveKnownCode(t *testing.T) {
	addr := startResolver(t)
	r := runWith(t, context.Background(), nil, "resolve", "-addr", addr, "abc")
	if r.code != exitOK || r.stdout != "https://example.com/a\n" || r.stderr != "" {
		t.Errorf("%+v", r)
	}
}

func TestResolveUnknownCode(t *testing.T) {
	addr := startResolver(t)
	r := runWith(t, context.Background(), nil, "resolve", "-addr", addr, "nope")
	if r.code != exitFailure || r.stdout != "" || r.stderr != "resolver answered: ERR not_found\n" {
		t.Errorf("%+v", r)
	}
}

func TestResolveUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no code":        {"resolve"},
		"two codes":      {"resolve", "abc", "def"},
		"empty code":     {"resolve", ""},
		"code with tab":  {"resolve", "a\tb"},
		"code with nl":   {"resolve", "abc\nPING"},
		"code w/ space":  {"resolve", "a b"},
		"unknown flag":   {"resolve", "-x", "abc"},
		"-addr no value": {"resolve", "-addr"},
	} {
		t.Run(name, func(t *testing.T) {
			r := runWith(t, context.Background(), nil, args...)
			if r.code != exitUsage || r.stdout != "" || !strings.Contains(r.stderr, "usage: linkctl resolve") {
				t.Errorf("%+v", r)
			}
		})
	}
}

func TestResolveServerDown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	r := runWith(t, context.Background(), nil, "resolve", "-addr", addr, "abc")
	if r.code != exitFailure || r.stdout != "" || !strings.HasPrefix(r.stderr, "linkctl resolve: connect:") {
		t.Errorf("%+v", r)
	}
}

func TestResolveSilentServerObeysTheContext(t *testing.T) {
	addr := startSilentServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	done := make(chan result, 1)
	go func() { done <- runWith(t, ctx, nil, "resolve", "-addr", addr, "abc") }()

	select {
	case r := <-done:
		if r.code != exitFailure || r.stdout != "" || !strings.Contains(r.stderr, "deadline exceeded") {
			t.Errorf("%+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("resolve did not return after its context ended")
	}
}
