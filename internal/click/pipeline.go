package click

import (
	"context"
	"runtime"
	"sync"
	"time"
)

// Metrics is what the pipeline reports about itself; observability.Metrics
// satisfies it. Implementations must be safe for concurrent use: Submit and
// every worker call them.
type Metrics interface {
	ObserveClickDropped()
	SetQueueDepth(n int)
}

// BatchSink receives every batch the store accepted; Counters satisfies it.
// Implementations must be safe for concurrent use: every worker calls Add,
// and must not modify the batch.
type BatchSink interface {
	Add(batch []Click)
}

const (
	defaultQueueSize     = 10000
	defaultBatchSize     = 500
	defaultFlushInterval = time.Second
)

// Pipeline is the Ingester that queues clicks and writes them to a Store in
// batches from a pool of workers. It is safe for concurrent use.
type Pipeline struct {
	store         Store
	queueSize     int
	workers       int
	batchSize     int
	flushInterval time.Duration
	metrics       Metrics
	sink          BatchSink

	queue  chan Click
	ctx    context.Context
	cancel context.CancelFunc

	// mu guards started and closed, and makes "check closed, then send" in
	// Submit atomic with respect to closing the queue in Shutdown.
	mu      sync.RWMutex
	started bool
	closed  bool

	wg   sync.WaitGroup
	done chan struct{} // closed when every worker has ended
}

var _ Ingester = (*Pipeline)(nil)

// PipelineOption configures a Pipeline in NewPipeline. Options are plain
// values and are safe to share between goroutines.
type PipelineOption func(*Pipeline)

// WithQueueSize sets how many clicks may wait for a worker. Default 10000.
func WithQueueSize(n int) PipelineOption {
	return func(p *Pipeline) {
		if n >= 1 {
			p.queueSize = n
		}
	}
}

// WithWorkers sets the number of workers. Default runtime.GOMAXPROCS(0).
func WithWorkers(n int) PipelineOption {
	return func(p *Pipeline) {
		if n >= 1 {
			p.workers = n
		}
	}
}

// WithBatchSize sets how many clicks a worker collects before it flushes.
// Default 500.
func WithBatchSize(n int) PipelineOption {
	return func(p *Pipeline) {
		if n >= 1 {
			p.batchSize = n
		}
	}
}

// WithFlushInterval sets how often a worker flushes a batch that is not full.
// Default 1 second.
func WithFlushInterval(d time.Duration) PipelineOption {
	return func(p *Pipeline) {
		if d > 0 {
			p.flushInterval = d
		}
	}
}

// WithMetrics sets where the pipeline reports drops and queue depth.
func WithMetrics(m Metrics) PipelineOption {
	return func(p *Pipeline) {
		if m != nil {
			p.metrics = m
		}
	}
}

// WithSink sets where stored batches go next.
func WithSink(s BatchSink) PipelineOption {
	return func(p *Pipeline) {
		p.sink = s
	}
}

// NewPipeline returns a pipeline that writes to store. Invalid option values
// are ignored and the default stays. Call Start to launch the workers.
func NewPipeline(store Store, opts ...PipelineOption) *Pipeline {
	ctx, cancel := context.WithCancel(context.Background())
	p := &Pipeline{
		store:         store,
		queueSize:     defaultQueueSize,
		workers:       runtime.GOMAXPROCS(0),
		batchSize:     defaultBatchSize,
		flushInterval: defaultFlushInterval,
		metrics:       noopMetrics{},
		ctx:           ctx,
		cancel:        cancel,
		done:          make(chan struct{}),
	}
	for _, opt := range opts {
		opt(p)
	}
	p.queue = make(chan Click, p.queueSize)
	return p
}

// Start launches the workers. It does nothing when the pipeline was already
// started or shut down.
func (p *Pipeline) Start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started || p.closed {
		return
	}
	p.started = true

	p.wg.Add(p.workers)
	for range p.workers {
		go p.work()
	}
	go func() {
		p.wg.Wait()
		p.cancel()
		close(p.done)
	}()
}

// Submit queues c without waiting and reports false when it was dropped
// because the queue is full or the pipeline is shut down.
func (p *Pipeline) Submit(c Click) bool {
	depth, ok := p.enqueue(c)
	if !ok {
		p.metrics.ObserveClickDropped()
		return false
	}
	p.metrics.SetQueueDepth(depth)
	return true
}

// enqueue is split from Submit so that the metrics are called after the lock
// is released: no goroutine holds two mutexes at once.
func (p *Pipeline) enqueue(c Click) (int, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return 0, false
	}
	select {
	case p.queue <- c:
		return len(p.queue), true
	default:
		return 0, false
	}
}

// Shutdown stops accepting clicks and waits until the workers have stored
// everything that was queued. When ctx ends first it cancels the pending
// store calls and returns ctx.Err(); a later Shutdown waits for the same end.
func (p *Pipeline) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.queue)
	}
	started := p.started
	p.mu.Unlock()

	if !started {
		p.cancel()
		return nil
	}

	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		p.cancel()
		return ctx.Err()
	}
}

func (p *Pipeline) work() {
	defer p.wg.Done()

	ticker := time.NewTicker(p.flushInterval)
	defer ticker.Stop()

	batch := make([]Click, 0, p.batchSize)
	for {
		select {
		case c, ok := <-p.queue:
			if !ok {
				p.flush(batch)
				return
			}
			batch = append(batch, c)
			if len(batch) >= p.batchSize {
				p.flush(batch)
				batch = make([]Click, 0, p.batchSize)
			}
		case <-ticker.C:
			if len(batch) > 0 {
				p.flush(batch)
				batch = make([]Click, 0, p.batchSize)
			}
		}
	}
}

// flush hands batch over for good: the caller must start a new slice, because
// the store and the sink may keep it.
func (p *Pipeline) flush(batch []Click) {
	if len(batch) == 0 {
		return
	}
	if err := p.store.Append(p.ctx, batch); err != nil {
		for range batch {
			p.metrics.ObserveClickDropped()
		}
		return
	}
	if p.sink != nil {
		p.sink.Add(batch)
	}
}

type noopMetrics struct{}

func (noopMetrics) ObserveClickDropped() {}

func (noopMetrics) SetQueueDepth(int) {}
