package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jh2wnemwx/rd-linkforge/internal/link"
	"github.com/jh2wnemwx/rd-linkforge/internal/store/postgres"
)

const (
	testPGDSN  = "postgres://lf:pg-password@db.invalid/lf"
	testMongo  = "mongodb://lf:mongo-password@mongo"
	testSecret = "0123456789abcdef0123456789abcdef"

	// testDatabase keeps this package's rows apart from the store tests,
	// which empty the tables of the database they are given and may run at
	// the same time.
	testDatabase = "linkforged_test"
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

func wantNoCredentials(t *testing.T, stderr string) {
	t.Helper()
	for _, s := range []string{"pg-password", "mongo-password", "secret@", testSecret} {
		if strings.Contains(stderr, s) {
			t.Errorf("stderr leaks %q: %s", s, stderr)
		}
	}
}

func TestRunUsageErrors(t *testing.T) {
	tests := []struct {
		name      string
		extra     map[string]string
		args      []string
		wantUsage bool
	}{
		{"argument", nil, []string{"links.jsonl"}, true},
		{"the old -db flag", nil, []string{"-db", "links.jsonl"}, true},
		{"invalid LF_LOG_LEVEL", map[string]string{"LF_LOG_LEVEL": "loud"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run(context.Background(), tt.args, testEnv(tt.extra), &stderr)
			if code != exitUsage {
				t.Errorf("code = %d, want %d; stderr: %s", code, exitUsage, stderr.String())
			}
			if tt.wantUsage && !strings.Contains(stderr.String(), "usage: linkforged") {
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
	if !strings.Contains(stderr.String(), "usage: linkforged") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunStartupFailures(t *testing.T) {
	tests := []struct {
		name       string
		extra      map[string]string
		wantPrefix string
	}{
		{"invalid configuration", map[string]string{"LF_CACHE_SIZE": "0", "LF_JWT_SECRET": "short"}, "invalid configuration:"},
		{"nobody listens", map[string]string{"LF_PG_DSN": "postgres://postgres:secret@127.0.0.1:1/x?connect_timeout=1"}, "connect to postgres:"},
		{"unparsable DSN", map[string]string{"LF_PG_DSN": "postgres://postgres:secret@127.0.0.1:port/x"}, "connect to postgres:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run(context.Background(), nil, testEnv(tt.extra), &stderr)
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

// testDSN returns the DSN of a database of its own on the server of
// LF_TEST_PG_DSN, with the schema applied and the links table empty. The test
// is skipped when the variable is not set.
func testDSN(t *testing.T) string {
	t.Helper()
	base := os.Getenv("LF_TEST_PG_DSN")
	if base == "" {
		t.Skip("LF_TEST_PG_DSN is not set: run `docker compose up -d --wait postgres` and see the README")
	}
	ctx := context.Background()

	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer admin.Close()
	// CREATE DATABASE has no IF NOT EXISTS; a database that exists, or that
	// a parallel run is creating, is fine.
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+testDatabase); err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (pgErr.Code != "42P04" && pgErr.Code != "23505") {
			t.Fatalf("create database: %v", err)
		}
	}

	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" {
		t.Fatalf("LF_TEST_PG_DSN must be a postgres:// URL")
	}
	u.Path = "/" + testDatabase
	dsn := u.String()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE links RESTART IDENTITY`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	st := postgres.NewLinkStore(pool)
	for _, l := range []link.Link{
		{Code: "hello1", Target: "https://go.dev", OwnerID: "u1"},
		{Code: "gone", Target: "https://old.example", OwnerID: "u1", ExpiresAt: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if _, err := st.Create(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	return dsn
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

// startedAddr returns the address of the "resolver started" record.
func (w *logWriter) startedAddr(t *testing.T) string {
	t.Helper()
	for _, line := range strings.Split(w.String(), "\n") {
		var rec struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "resolver started" {
			return rec.Addr
		}
	}
	t.Fatalf("no resolver started record in the log:\n%s", w.String())
	return ""
}

func ask(conn net.Conn, r *bufio.Reader, line string) (string, error) {
	if _, err := fmt.Fprintf(conn, "%s\n", line); err != nil {
		return "", err
	}
	answer, err := r.ReadString('\n')
	return strings.TrimSuffix(answer, "\n"), err
}

func TestRunServesPostgresUntilCancelled(t *testing.T) {
	env := testEnv(map[string]string{"LF_PG_DSN": testDSN(t), "LF_TCP_ADDR": freeAddr(t)})
	logs := newLogWriter()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- run(ctx, nil, env, logs) }()

	select {
	case <-logs.started:
	case code := <-done:
		t.Fatalf("run returned %d before the resolver started:\n%s", code, logs.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("the resolver did not start:\n%s", logs.String())
	}
	addr := logs.startedAddr(t)

	var wg sync.WaitGroup
	for range 4 {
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
				{"RESOLVE hello1", "OK https://go.dev"},
				{"RESOLVE hello1", "OK https://go.dev"}, // from the cache now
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
	if strings.Contains(logs.String(), "linkforge@") {
		t.Errorf("the log leaks the DSN:\n%s", logs.String())
	}

	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Error("the port still accepts connections after run returned")
	}
}
