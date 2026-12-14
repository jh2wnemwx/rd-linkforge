package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
	"unicode"
)

const (
	defaultResolverAddr = "127.0.0.1:7070"
	// resolveTimeout bounds the whole command: connecting, asking and reading.
	resolveTimeout = 5 * time.Second
)

func runResolve(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("resolve", "[-addr HOST:PORT] CODE", stderr)
	addr := flags.String("addr", defaultResolverAddr, "address of the resolver")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, "linkctl resolve: exactly one CODE is required")
		flags.Usage()
		return exitUsage
	}
	code := flags.Arg(0)
	// A space or a newline would break the one-line protocol.
	if code == "" || strings.ContainsFunc(code, unicode.IsSpace) {
		fmt.Fprintf(stderr, "linkctl resolve: invalid code %q\n", code)
		flags.Usage()
		return exitUsage
	}

	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()

	answer, err := resolve(ctx, *addr, code)
	if err != nil {
		fmt.Fprintf(stderr, "linkctl resolve: %v\n", err)
		return exitFailure
	}
	if target, ok := strings.CutPrefix(answer, "OK "); ok {
		fmt.Fprintln(stdout, target)
		return exitOK
	}
	fmt.Fprintf(stderr, "resolver answered: %s\n", answer)
	return exitFailure
}

// resolve asks the resolver at addr for code and returns its answer line
// without the line ending.
func resolve(ctx context.Context, addr, code string) (string, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", fmt.Errorf("connect: %w", err)
	}
	defer conn.Close() // nothing is lost: the answer is already read or failed

	// A blocked read does not watch ctx; an expired deadline wakes it.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	if _, err := fmt.Fprintf(conn, "RESOLVE %s\n", code); err != nil {
		return "", fmt.Errorf("send to %s: %w", addr, err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		return "", fmt.Errorf("read from %s: %w", addr, err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}
