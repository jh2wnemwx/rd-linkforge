# Linkforge

A URL shortener with real-time click analytics, built incrementally as the course project for **Golang for developers**.

The design is specified in the project TDD; this repository is the skeleton it describes.

## Current state

**M1–M7 implemented; the rest is skeleton.** Every seam in the architecture exists as an interface with a Null Object implementation that satisfies it and does nothing; each milestone adds real implementations next to them. So far these are real:

- **M1–M2:** the base62 codec, the in-memory link store and the `Shortener` service (`link.Service`).
- **M3:** environment configuration (`config.EnvLoader`), JSON Lines and CSV link files (`internal/linkio`) and the `linkctl` operator CLI.
- **M4:** in `pkg/`, an LRU cache (`cache.LRU`), a trie for alias autocomplete (`trie.Trie`), a top-K heap (`topk.TopK`) and a short-code generator (`shortid.CodeGenerator`). `link.Service` can take a cache through the `WithCache` option, and `*cache.LRU[string, link.Link]` satisfies it.
- **M5:** in `internal/click`, the click pipeline (`click.Pipeline`, the `Ingester`) that stores clicks in batches from a worker pool, and the in-memory counters (`click.Counters`, the `Aggregator`) it feeds. `cache.LRU` is now safe for concurrent use. Nothing calls them yet; the tests are the only caller.
- **M6:** the TCP resolver (`tcp.Server`, the first `transport.Server`), the service binary `linkforged` that serves a `linkctl` database through it with the LRU in front of the store, `linkctl resolve`, and a Docker image.
- **M7:** PostgreSQL stores for links and users (`internal/store/postgres`), a MongoDB click store (`internal/store/mongodb`), generated codes in `link.Service` (`WithCodeGenerator`, with IDs from the database), and `compose.yaml`. `linkforged` now serves the links of PostgreSQL.

Everything else is still a `Noop*`.

Each file declares exactly one interface alongside its no-op implementation, so the compile-time contract and its placeholder stay together. Types shared by several interfaces live in the package's `model.go`.

## The Shortener

`link.Service` (in `internal/link`) is the first real implementation of `link.Shortener`, the domain service every transport sits in front of. It works against any `link.Store`; `internal/store` provides an in-memory one.

- **Shorten** validates the target (`http`/`https` only), the owner and the expiry, then stores the link under either a custom alias (3–32 chars of `[A-Za-z0-9_-]`, reserved words such as `api` and `admin` rejected) or a generated 6-character base62 code.
- **Resolve** looks a code up and returns `ErrExpired` once the link's expiry has passed.
- **List** returns an owner's links, cursor-paginated (default 20, max 100 per page).
- **Delete** removes a link, but only for its owner (`ErrForbidden` otherwise).

With `WithCodeGenerator`, Shorten takes random codes from a generator (`shortid.CodeGenerator`, retrying a taken code up to 3 times) and leaves the ID to the store. `linkforged` serves the links over the TCP resolver; see [TCP resolver and Docker](#tcp-resolver-and-docker).

## linkctl

`linkctl` is the operator CLI. It keeps links in a JSON Lines database file.

| Command | What it does |
|---|---|
| `linkctl import -in FILE -db FILE` | shortens every target in a text file (one URL per line; blank lines and `#` comments are ignored) for the owner `cli`, and adds the links to the database. A second import continues the numbering. |
| `linkctl export -db FILE [-out FILE]` | writes the database as CSV to `-out`, or to stdout |
| `linkctl config` | loads the configuration from the environment and checks it |
| `linkctl resolve [-addr HOST:PORT] CODE` | asks a running resolver (default `127.0.0.1:7070`) where CODE leads and prints the target; any other answer is printed to stderr with exit code 1 |
| `linkctl version` | prints the version |

Results go to stdout; logs, errors and usage go to stderr. Exit codes: `0` success, `1` the command ran and failed (including an import that skipped a target), `2` wrong usage.

Import a list of URLs, then export it:

```console
$ cat targets.txt
# links to shorten
https://example.com
https://go.dev/doc/

$ go run ./cmd/linkctl import -in targets.txt -db links.jsonl
imported: 2
skipped: 0

$ go run ./cmd/linkctl export -db links.jsonl
id,code,target,owner_id,created_at,expires_at
1,000001,https://example.com,cli,2026-11-15T18:22:47Z,
2,000002,https://go.dev/doc/,cli,2026-11-15T18:22:47Z,
```

## Configuration

Configuration comes only from the environment. Values are trimmed of surrounding spaces, and a blank value counts as unset. `linkctl config` reports every problem at once.

| Variable | Default | Rule |
|---|---|---|
| `LF_HTTP_ADDR` | `:8080` | `host:port`, port 1–65535; an empty host means all interfaces |
| `LF_ADMIN_ADDR` | `127.0.0.1:6060` | same as above |
| `LF_TCP_ADDR` | `:7070` | same as above |
| `LF_PG_DSN` | — | required |
| `LF_MONGO_URI` | — | required |
| `LF_JWT_SECRET` | — | required, at least 32 bytes |
| `LF_CACHE_SIZE` | `100000` | integer greater than 0 |
| `LF_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` (case-insensitive) |

`LF_PG_DSN`, `LF_MONGO_URI` and `LF_JWT_SECRET` are shown as `[redacted]` whenever the configuration is logged.

## Running the tests

```bash
go test ./...                  # application module
go test -race ./...            # same, with the race detector
go test ./internal/link/...    # just the Shortener
cd pkg && go test ./...        # the separate pkg/ module isn't covered by the root ./...
```

The store tests run against real databases and are skipped without them; see [Databases](#databases).

`make test` runs both modules with `-race`.

## Complexity

n is the number of stored items, L the length of the word or prefix, k the number of words returned, m the length of the longest returned word, and N the size of the top-K heap.

| Structure | Operation | Average | Worst case |
|---|---|---|---|
| LRU | `Get` | O(1) | O(n) |
| LRU | `Put` | O(1) | O(n) |
| trie | `Insert` | O(L) | O(L) |
| trie | `WithPrefix` | O(L + k) | O(n) |
| topk | `Add` | O(log N) | O(log N) |
| topk | `Result` | O(N log N) | O(N log N) |

`LRU.Get` moves the entry it finds to the front, and it is still O(1) because neither step searches or shifts anything. The map takes the key straight to its element in the list, and the doubly linked list (`container/list`) moves that element to the front by relinking a few pointers, however long the list is. The O(n) worst case comes only from the map, when every key lands in the same hash bucket.

Notes on the other rows:
- `Insert` never depends on n, only on the length of the word.
- The trie never keeps a branch that leads to no word, so `WithPrefix` visits at most the nodes of the k words it returns. Its exact cost is O(L + k·m): proportional to the output, not to the size of the trie.
- The `WithPrefix` worst case is k = n, when every stored word matches (an empty prefix, or one shared by all words, with no limit). With L ≤ 32 and m ≤ 32, because aliases are at most 32 characters, O(L + k·m) becomes O(32 + 32n) = O(n). The 32-character cap comes from alias validation, not from the trie itself. For words of unbounded length, the bound is O(total characters stored).
- Each node keeps its children in a slice sorted by byte, so `Insert` and the prefix walk find a child by binary search, and `WithPrefix` reads children in order without sorting. A node has at most 256 children (one per byte value), so the binary search and the slice insert are constant factors, not terms in the bound.
- Array or sorted slice: an earlier version gave every node a 256-slot array of child pointers, so every node took 2 KB however many children it had. 10 000 six-character words (41 333 nodes) took about 95 MB of heap with the array and about 2 MB with the sorted slice. The expected trade-off of memory against speed did not show up: the slice made `WithPrefix` 15–25× faster as well, because the walk visits only the children that exist instead of scanning 256 slots per node. The array's only remaining advantage is finding one child by a single index instead of a binary search of at most 8 comparisons. That cost falls on `Insert` and on the walk down the prefix, which are not benchmarked here.
- `Add` is O(1) when the new item doesn't beat the worst one kept, which is the common case once the heap is full.

## Benchmarks

`make bench` on an Apple M3 Max with Go 1.27.3:

```
cd pkg && go test -run '^$' -bench . -benchmem ./...
goos: darwin
goarch: arm64
pkg: github.com/skskuzan/rd-linkforge/pkg/cache
cpu: Apple M3 Max
BenchmarkLRUGetHit-16    	86168084	        14.10 ns/op	       0 B/op	       0 allocs/op
PASS
ok  	github.com/skskuzan/rd-linkforge/pkg/cache	1.594s
PASS
ok  	github.com/skskuzan/rd-linkforge/pkg/shortid	0.388s
PASS
ok  	github.com/skskuzan/rd-linkforge/pkg/topk	0.382s
goos: darwin
goarch: arm64
pkg: github.com/skskuzan/rd-linkforge/pkg/trie
cpu: Apple M3 Max
BenchmarkWithPrefix/limit=10-16         	 2744392	       426.7 ns/op	        10.00 words/op	     576 B/op	      15 allocs/op
BenchmarkWithPrefix/all-16              	  145795	      8208 ns/op	       277.0 words/op	   11544 B/op	     286 allocs/op
PASS
ok  	github.com/skskuzan/rd-linkforge/pkg/trie	2.761s
```

A cache hit makes no allocations at all, so the redirect hot path adds no work for the garbage collector. `WithPrefix` on 10 000 words makes about one allocation per word it returns (each result string) plus a few for growing the result slice, so capping it at 10 results makes it about 19× faster than returning all 277 matches.

## TCP resolver and Docker

`linkforged` serves the links of PostgreSQL and answers on `LF_TCP_ADDR` (default `:7070`) with one text line per request, at most 4096 bytes:

| Request | Answer |
|---|---|
| `PING` | `PONG` |
| `RESOLVE <code>` | `OK <target>`, `ERR not_found` (unknown or expired) or `ERR internal` |
| `QUIT` | the server closes the connection |
| anything else | `ERR bad_request`; a line over 4096 bytes gets `ERR line_too_long` and is closed |

```bash
docker compose up -d --build --wait     # PostgreSQL, MongoDB and linkforged; see Databases
docker compose exec postgres psql -U postgres -d linkforge \
  -c "insert into links (code, target_url, owner_id) values ('hello1', 'https://go.dev', 'u1')"
go run ./cmd/linkctl resolve hello1     # https://go.dev
```

`docker stop` sends SIGTERM to `linkforged`, which runs as PID 1 thanks to the exec-form `ENTRYPOINT`. The resolver stops accepting, closes idle connections at once, and lets a command in progress finish and send its answer before it closes that connection too. After 15 seconds it gives up and closes everything. It logs `resolver stopped` and exits with 0, well before Docker's 10-second kill.

## Databases

PostgreSQL is the source of truth for **links** and **users**: they are relational, small, and must survive restarts. A unique index, not a check in the code, decides who wins a race for the same code or email. MongoDB keeps the raw **clicks**: many small documents, written in batches and never changed. A TTL index drops them after 90 days, so no cleanup job is needed. The schema is [schema.sql](internal/store/postgres/schema.sql), applied by `postgres.Migrate` at startup.

- `links`: `code` unique (the key of every redirect); `(owner_id, id)` for an owner's pages in ID order.
- `users`: unique `lower(email)`, so `Ann@x.com` and `ann@x.com` are one account.
- `clicks` (MongoDB): `(code, ts)` for one link's clicks in a time window; `ts` with a 90-day TTL.

```bash
docker compose up -d --wait postgres mongo      # just the databases, for the tests
export LF_TEST_PG_DSN=postgres://postgres:linkforge@localhost:5432/linkforge
export LF_TEST_MONGO_URI=mongodb://localhost:27017
go test -race ./...
docker compose up -d --build --wait             # the whole service, resolver on :7070
docker compose down -v                          # stop and delete everything
```

## Concurrency

- **Counters** are owned by one goroutine started in `NewCounters`. Nobody else touches the counts: `Add`, `Series` and `Top` send it a function over an unbuffered channel, and queries get the answer back on a reply channel with room for one value. `Close` closes a `done` channel (once) that ends the owner and unblocks every waiting caller.
- **Pipeline** has one `sync.RWMutex`. It guards the `closed` flag and the closing of the queue, so a send can never hit a closed channel. `Submit` only reads the flag, so it takes the read lock: many redirects can submit at once, and the non-blocking `select` means none of them waits for the queue. `Start` takes the write lock too, so launching workers cannot race with shutting down.
- **Only `Shutdown` closes the queue**, under the write lock. It is the single sender-side owner.
- **Shutdown order:** refuse new clicks and close the queue → each worker drains the queue, flushes its last batch to the store and then to the sink, and ends → once all workers have ended, the pipeline context is cancelled. If the caller's deadline comes first, `Shutdown` cancels that context early so that a stuck `Store.Append` returns.
- `cache.LRU` uses a plain `sync.Mutex`: even `Get` reorders the list, so every method writes.

## Layout

```
cmd/      linkforged        service binary — resolver over PostgreSQL  M6 / M7
          linkctl           operator CLI   — import, export, config, resolve

pkg/                        reusable libraries — a separate Go module
  shortid/  Codec           unused stub — base62 lives in internal/base62
            Generator       collision-resistant code issuing           M4
            CodeGenerator   Generator: 19 random bits + 16-bit counter M4
  cache/    Cache[K,V]      bounded cache on the redirect hot path     M4
            LRU[K,V]        Cache with least-recently-used eviction    M4
  trie/     Trie            prefix tree over bytes, alias autocomplete M4
  topk/     TopK            the N best items of a stream, bounded heap M4

internal/                   application code
  link/     Store           link persistence, declared by its consumer M1 / M7
            Shortener       the domain service behind every transport  M2
  store/    Store           in-memory link.Store implementation        M1
    postgres/ LinkStore     link.Store in PostgreSQL                   M7
              UserStore     auth.UserStore in PostgreSQL               M7
    mongodb/  ClickStore    click.Store in MongoDB, 90-day TTL         M7
  base62/                   base62 encode/decode used for link codes   M1
  click/    Ingester        non-blocking submission from the hot path  M5
            Pipeline        Ingester: bounded queue, workers, batches  M5
            Store           append-only raw event persistence          M7
            Aggregator      time series and top-N queries              M5
            Counters        Aggregator owned by a single goroutine     M5
            Publisher       fan-out to live WebSocket subscribers      M9
  auth/     Issuer          access token minting                       M9
            Verifier        token validation for middleware            M9
            UserStore       account persistence                        M7
  transport/Server          uniform listener lifecycle                 M6 / M8
    tcp/    Server          line-protocol resolver over TCP            M6
  config/   Loader          environment-only configuration             M3
  observability/Metrics     counters and histograms                    M10

Dockerfile                  multi-stage image of linkforged, non-root  M6
compose.yaml                PostgreSQL, MongoDB and linkforged         M7
```

The `pkg/` tree is a second module so that reusable libraries stay free of any dependency on application code; `go.work` ties the two together for local development.

## Design rules

These hold for every milestone.

1. **Interfaces are declared by the consumer.** `link.Store` lives in `internal/link` because the shortener is what needs it — not beside any implementation. Constructors return concrete types.
2. **The dependency arrow points inwards.** `internal/link` and `internal/click` may not import a transport or a storage package.
3. **Analytics never blocks a redirect.** `Ingester.Submit` drops events under saturation rather than applying backpressure.
4. **Every listener shares one lifecycle contract**, which is what makes a single coordinated graceful shutdown possible.

## Working on it

```bash
make            # vet, lint and test — the same gates CI runs
make build
make test
make cover
make bench
make tidy
```

Requires Go 1.25+. Linting uses [golangci-lint](https://golangci-lint.run) (`brew install golangci-lint`).

## Milestones

| # | Lessons | Scope |
|---|---|---|
| M0 | 1 | Toolchain, module layout, CI |
| M1 | 2–3 | base62 codec, `Link` model, in-memory store |
| M2 | 4–5 | Methods, interfaces, generics, error values |
| M3 | 6–7 | Files and `context`, CLI, `slog`, tests |
| M4 | 8–9 | Own hash table, LRU, trie, top-N heap |
| M5 | 10–11 | Ingestion pipeline, worker pool, synchronisation |
| M6 | 12–13 | TCP resolver, graceful shutdown, Docker |
| M7 | 14 | PostgreSQL and MongoDB stores |
| M8 | 15–16 | `net/http` first, then a framework; REST and Swagger |
| M9 | 17–19 | Validation, JWT and middleware, WebSockets |
| M10 | 20–21 | Production hardening and project defence |
