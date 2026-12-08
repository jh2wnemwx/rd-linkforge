// Command linkforged is the Linkforge service. For now it serves the links of
// a database file written by "linkctl import" over the TCP resolver.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jh2wnemwx/rd-linkforge/internal/config"
	"github.com/jh2wnemwx/rd-linkforge/internal/link"
	"github.com/jh2wnemwx/rd-linkforge/internal/linkio"
	"github.com/jh2wnemwx/rd-linkforge/internal/store"
	"github.com/jh2wnemwx/rd-linkforge/internal/transport"
	"github.com/jh2wnemwx/rd-linkforge/internal/transport/tcp"
	"github.com/skskuzan/rd-linkforge/pkg/cache"
)

// Exit codes.
const (
	exitOK      = 0 // stopped cleanly
	exitFailure = 1 // could not start, or could not stop in time
	exitUsage   = 2 // used wrongly
)

// shutdownTimeout is how long the listeners get to finish their work after a
// stop signal.
const shutdownTimeout = 15 * time.Second

const usage = "usage: linkforged -db FILE\n"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.LookupEnv, os.Stderr)
	stop()
	os.Exit(code)
}

// run starts the service, serves until ctx ends and returns the exit code.
func run(ctx context.Context, args []string, env func(string) (string, bool), stderr io.Writer) int {
	flags := flag.NewFlagSet("linkforged", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, usage)
		flags.PrintDefaults()
	}
	db := flags.String("db", "", "database file (JSON Lines) written by linkctl import (required)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage // the flag package already printed the error and usage
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "linkforged: unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return exitUsage
	}
	if *db == "" {
		fmt.Fprintln(stderr, "linkforged: flag -db is required")
		flags.Usage()
		return exitUsage
	}

	levelText, _ := env("LF_LOG_LEVEL")
	level, err := config.ParseLevel(levelText)
	if err != nil {
		fmt.Fprintf(stderr, "linkforged: LF_LOG_LEVEL %q: %v\n", levelText, err)
		return exitUsage
	}
	logger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := config.NewEnvLoader(env).Load(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "invalid configuration: %v\n", err)
		return exitFailure
	}

	st, loaded, err := loadStore(ctx, *db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailure
	}

	lru, err := cache.NewLRU[string, link.Link](cfg.CacheSize)
	if err != nil {
		fmt.Fprintf(stderr, "create cache: %v\n", err)
		return exitFailure
	}
	// Only Resolve is called from here on, and it only reads the store, so
	// the connections may share the service.
	svc := link.NewService(st, link.WithCache(lru))

	var srv transport.Server = tcp.NewServer(cfg.TCPAddr, svc, tcp.WithLogger(logger))
	// The stop signal cancels ctx, but the commands in progress must still
	// finish: the server cancels its Resolve calls itself when Shutdown runs
	// out of time.
	if err := srv.Start(context.WithoutCancel(ctx)); err != nil {
		fmt.Fprintf(stderr, "start resolver: %v\n", err)
		return exitFailure
	}
	logger.Info("resolver started", "addr", srv.Addr(), "links", loaded)

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("resolver shutdown failed", "err", err)
		return exitFailure
	}
	logger.Info("resolver stopped")
	return exitOK
}

// connect opens a pool to PostgreSQL, checks that it answers and applies the
// schema. The DSN carries the password, so no message repeats it.
func connect(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		// pgx's parse error quotes the DSN (with the password masked), so
		// only the kind of failure is reported.
		return nil, fmt.Errorf("connect to postgres: LF_PG_DSN: %w", config.ErrInvalid)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	if err := postgres.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return pool, nil
}
