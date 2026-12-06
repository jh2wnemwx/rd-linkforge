package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jh2wnemwx/rd-linkforge/internal/link"
	"github.com/jh2wnemwx/rd-linkforge/internal/linkio"
)

const (
	testPGDSN  = "postgres://lf:pg-password@db/lf"
	testMongo  = "mongodb://lf:mongo-password@mongo"
	testSecret = "0123456789abcdef0123456789abcdef"
)

// testEnv returns a valid environment plus extra, so the tests never see the
// real one.
func testEnv(extra map[string]string) func(string) (string, bool) {
	env := map[string]string{
		"LF_PG_DSN":     testPGDSN,
		"LF_MONGO_URI":  testMongo,
		"LF_JWT_SECRET": testSecret,
	}
	for k, v := range extra {
		env[k] = v
	}
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

// writeDB writes links to a database file inside a fresh t.TempDir().
func writeDB(t *testing.T, links ...link.Link) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "links.jsonl")
	if err := linkio.SaveFile(path, links); err != nil {
		t.Fatal(err)
	}
	return path
}

func testLinks() []link.Link {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	return []link.Link{
		{ID: 1, Code: "000001", Target: "https://example.com", OwnerID: "cli", CreatedAt: created},
		{ID: 2, Code: "000002", Target: "https://go.dev", OwnerID: "cli", CreatedAt: created},
		{ID: 3, Code: "gone", Target: "https://old.example", OwnerID: "cli", CreatedAt: created,
			ExpiresAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
}

// freeAddr returns a loopback address with a port that was free a moment ago.
// The configuration does not accept port 0.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func wantNoCredentials(t *testing.T, stderr string) {
	t.Helper()
	for _, s := range []string{"pg-password", "mongo-password", testSecret} {
		if strings.Contains(stderr, s) {
			t.Errorf("stderr leaks %q: %s", s, stderr)
		}
	}
}

func TestRunUsageErrors(t *testing.T) {
	db := writeDB(t, testLinks()...)
	tests := []struct {
		name      string
		extra     map[string]string
		args      []string
		wantUsage bool
	}{
		{"no -db", nil, nil, true},
		{"empty -db", nil, []string{"-db", ""}, true},
		{"unknown flag", nil, []string{"-db", db, "-x"}, true},
		{"extra argument", nil, []string{"-db", db, "extra"}, true},
		{"invalid LF_LOG_LEVEL", map[string]string{"LF_LOG_LEVEL": "loud"}, []string{"-db", db}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run(context.Background(), tt.args, testEnv(tt.extra), &stderr)
			if code != exitUsage {
				t.Errorf("code = %d, want %d; stderr: %s", code, exitUsage, stderr.String())
			}
			if tt.wantUsage && !strings.Contains(stderr.String(), "usage:") {
				t.Errorf("stderr has no usage text: %s", stderr.String())
			}
			wantNoCredentials(t, stderr.String())
		})
	}
}

func TestRunHelp(t *testing.T) {
	var stderr bytes.Buffer
	if code := run(context.Background(), []string{"-h"}, testEnv(nil), &stderr); code != exitOK {
		t.Errorf("code = %d, want %d", code, exitOK)
	}
	if !strings.Contains(stderr.String(), "usage: linkforged -db FILE") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunStartupFailures(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })

	good := writeDB(t, testLinks()...)
	twin := testLinks()[0]
	twin.ID = 9
	duplicate := writeDB(t, testLinks()[0], twin)
	missing := filepath.Join(t.TempDir(), "missing.jsonl")

	tests := []struct {
		name       string
		extra      map[string]string
		db         string
		wantPrefix string
	}{
		{"invalid configuration", map[string]string{"LF_CACHE_SIZE": "0", "LF_JWT_SECRET": "short"}, good, "invalid configuration:"},
		{"missing database", nil, missing, "load database:"},
		{"two equal codes", nil, duplicate, "restore link 9 (000001):"},
		{"address in use", map[string]string{"LF_TCP_ADDR": busy.Addr().String()}, good, "start resolver:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run(context.Background(), []string{"-db", tt.db}, testEnv(tt.extra), &stderr)
			if code != exitFailure {
				t.Errorf("code = %d, want %d", code, exitFailure)
			}
			if !strings.HasPrefix(stderr.String(), tt.wantPrefix) {
				t.Errorf("stderr = %q, want it to start with %q", stderr.String(), tt.wantPrefix)
			}
			wantNoCredentials(t, stderr.String())
		})
	}
}

// logWriter collects the log of run. It is safe for concurrent use and
// closes started when the log first says that the resolver started.
type logWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	started chan struct{}
	seen    bool
}

func newLogWriter() *logWriter { return &logWriter{started: make(chan struct{})} }

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if !w.seen && strings.Contains(w.buf.String(), `"msg":"resolver started"`) {
		w.seen = true
		close(w.started)
	}
	return n, err
}

func (w *logWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// startedRecord returns the "resolver started" record of the log.
func (w *logWriter) startedRecord(t *testing.T) (addr string, links int) {
	t.Helper()
	for _, line := range strings.Split(w.String(), "\n") {
		var rec struct {
			Msg   string `json:"msg"`
			Addr  string `json:"addr"`
			Links int    `json:"links"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "resolver started" {
			return rec.Addr, rec.Links
		}
	}
	t.Fatalf("no resolver started record in the log:\n%s", w.String())
	return "", 0
}

func ask(conn net.Conn, r *bufio.Reader, line string) (string, error) {
	if _, err := fmt.Fprintf(conn, "%s\n", line); err != nil {
		return "", err
	}
	answer, err := r.ReadString('\n')
	return strings.TrimSuffix(answer, "\n"), err
}

func TestRunServesUntilCancelled(t *testing.T) {
	db := writeDB(t, testLinks()...)
	env := testEnv(map[string]string{"LF_TCP_ADDR": freeAddr(t)})
	logs := newLogWriter()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"-db", db}, env, logs) }()

	select {
	case <-logs.started:
	case code := <-done:
		t.Fatalf("run returned %d before the resolver started:\n%s", code, logs.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("the resolver did not start:\n%s", logs.String())
	}
	addr, loaded := logs.startedRecord(t)
	if loaded != 3 {
		t.Errorf("links = %d, want 3", loaded)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			r := bufio.NewReader(conn)
			for _, tc := range []struct{ send, want string }{
				{"RESOLVE 000001", "OK https://example.com"},
				{"RESOLVE 000001", "OK https://example.com"}, // from the cache now
				{"RESOLVE 000002", "OK https://go.dev"},
				{"RESOLVE nope", "ERR not_found"},
				{"RESOLVE gone", "ERR not_found"},
				{"PING", "PONG"},
			} {
				got, err := ask(conn, r, tc.send)
				if err != nil || got != tc.want {
					t.Errorf("%q -> %q, %v; want %q", tc.send, got, err, tc.want)
					return
				}
			}
		}()
	}
	wg.Wait()

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("run = %d, want %d:\n%s", code, exitOK, logs.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after the context was cancelled")
	}
	if !strings.Contains(logs.String(), `"msg":"resolver stopped"`) {
		t.Errorf("the log does not say that the resolver stopped:\n%s", logs.String())
	}
	wantNoCredentials(t, logs.String())

	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Error("the port still accepts connections after run returned")
	}
}
