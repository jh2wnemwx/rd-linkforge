package click

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/skskuzan/rd-linkforge/pkg/topk"
)

// Errors returned by Counters.
var (
	ErrInvalidGranularity = errors.New("click: invalid granularity")
	ErrInvalidN           = errors.New("click: n must be positive")
	ErrClosed             = errors.New("click: counters are closed")
)

// Counters counts clicks per link and per UTC hour, in memory. It is safe for
// concurrent use: the counts are owned by a single goroutine, and every
// method sends that goroutine a request instead of taking a lock.
type Counters struct {
	ops     chan func(counts)
	done    chan struct{} // closed by Close
	stopped chan struct{} // closed when the owner goroutine has ended
	once    sync.Once
}

var (
	_ Aggregator = (*Counters)(nil)
	_ BatchSink  = (*Counters)(nil)
)

// counts maps a code to the Unix second of each hour bucket's start and the
// clicks in it. Only the owner goroutine touches it.
type counts map[string]map[int64]int64

// NewCounters starts the owner goroutine. Call Close to stop it.
func NewCounters() *Counters {
	c := &Counters{
		ops:     make(chan func(counts)),
		done:    make(chan struct{}),
		stopped: make(chan struct{}),
	}
	go c.run(counts{})
	return c
}

func (c *Counters) run(state counts) {
	defer close(c.stopped)
	for {
		select {
		case op := <-c.ops:
			op(state)
		case <-c.done:
			return
		}
	}
}

// Add counts the clicks of batch and returns when the owner goroutine has
// taken them. Clicks with an empty Code are ignored. After Close it does
// nothing.
func (c *Counters) Add(batch []Click) {
	// Summing here, in the caller's goroutine, keeps the owner's work short
	// and means the owner never reads batch, which the caller may reuse.
	delta := make(map[string]map[int64]int64)
	for _, click := range batch {
		if click.Code == "" {
			continue
		}
		hours := delta[click.Code]
		if hours == nil {
			hours = make(map[int64]int64)
			delta[click.Code] = hours
		}
		hours[hourStart(click.At)]++
	}
	if len(delta) == 0 {
		return
	}

	op := func(state counts) {
		for code, hours := range delta {
			own := state[code]
			if own == nil {
				own = make(map[int64]int64)
				state[code] = own
			}
			for h, n := range hours {
				own[h] += n
			}
		}
	}
	select {
	case c.ops <- op:
	case <-c.done:
	}
}

// Series returns the clicks of code in w, per hour or per UTC day, in
// ascending order of Start. Buckets without clicks are left out.
func (c *Counters) Series(ctx context.Context, code string, w Window, g Granularity) ([]Bucket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g != GranularityHour && g != GranularityDay {
		return nil, ErrInvalidGranularity
	}
	return query(ctx, c, func(state counts) []Bucket {
		return state.series(code, w, g)
	})
}

// Top returns the n codes with the most clicks in w, best first; a tie goes
// to the smaller code. Codes without clicks in w are left out.
func (c *Counters) Top(ctx context.Context, w Window, n int) ([]Total, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if n < 1 {
		return nil, ErrInvalidN
	}
	return query(ctx, c, func(state counts) []Total {
		return state.top(w, n)
	})
}

// Close stops the owner goroutine and waits for it to end. It may be called
// more than once and at the same time as the other methods.
func (c *Counters) Close() {
	c.once.Do(func() { close(c.done) })
	<-c.stopped
}

// query runs f in the owner goroutine and returns its result. The reply
// channel has room for one value, so the owner never waits for a caller that
// gave up.
func query[T any](ctx context.Context, c *Counters, f func(counts) T) (T, error) {
	var zero T
	select {
	case <-c.done:
		return zero, ErrClosed
	default:
	}

	reply := make(chan T, 1)
	op := func(state counts) { reply <- f(state) }
	select {
	case c.ops <- op:
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-c.done:
		return zero, ErrClosed
	}

	select {
	case v := <-reply:
		return v, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-c.done:
		return zero, ErrClosed
	}
}

func (state counts) series(code string, w Window, g Granularity) []Bucket {
	sums := make(map[int64]int64)
	for h, n := range state[code] {
		if !inWindow(h, w) {
			continue
		}
		if g == GranularityDay {
			h = time.Unix(h, 0).UTC().Truncate(24 * time.Hour).Unix()
		}
		sums[h] += n
	}

	out := make([]Bucket, 0, len(sums))
	for start, n := range sums {
		out = append(out, Bucket{Start: time.Unix(start, 0).UTC(), Clicks: n})
	}
	slices.SortFunc(out, func(a, b Bucket) int { return a.Start.Compare(b.Start) })
	return out
}

func (state counts) top(w Window, n int) []Total {
	best, err := topk.New(n)
	if err != nil {
		// Top has already rejected n < 1, the only way New fails.
		return nil
	}
	for code, hours := range state {
		var sum int64
		for h, clicks := range hours {
			if inWindow(h, w) {
				sum += clicks
			}
		}
		if sum > 0 {
			best.Add(code, sum)
		}
	}

	items := best.Result()
	out := make([]Total, len(items))
	for i, it := range items {
		out[i] = Total{Code: it.Key, Clicks: it.Count}
	}
	return out
}

// hourStart returns the Unix second at which the UTC hour of t starts.
func hourStart(t time.Time) int64 {
	return t.UTC().Truncate(time.Hour).Unix()
}

// inWindow selects an hour bucket by its start: From <= start < To.
func inWindow(start int64, w Window) bool {
	t := time.Unix(start, 0)
	return !t.Before(w.From) && t.Before(w.To)
}
