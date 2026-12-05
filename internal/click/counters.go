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
)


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

