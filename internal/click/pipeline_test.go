package click

import (
	"context"
	"testing"
	"time"

	"github.com/jh2wnemwx/rd-linkforge/internal/observability"
)

var _ Metrics = observability.NoopMetrics{}

func TestPipelineSecondStartAddsNoWorkers(t *testing.T) {
	st := newHW5Store()
	p := NewPipeline(st, WithWorkers(1), WithBatchSize(2), WithFlushInterval(time.Hour))
	p.Start()
	p.Start()
	for range 4 {
		p.Submit(hw5Click("a"))
	}
	hw5Shutdown(t, p)
	// One worker fills two full batches; a second worker would split them.
	if got := st.sizes(); len(got) != 2 || got[0] != 2 || got[1] != 2 {
		t.Errorf("batch sizes = %v, want [2 2]", got)
	}
}

func TestPipelineStartAfterShutdownDoesNothing(t *testing.T) {
	st := newHW5Store()
	p := NewPipeline(st, WithWorkers(1))
	hw5Shutdown(t, p)
	p.Start()
	if p.Submit(hw5Click("a")) {
		t.Error("Submit accepted an event after Shutdown")
	}
	hw5Shutdown(t, p)
	if st.total() != 0 {
		t.Errorf("stored %d events, want 0", st.total())
	}
}

func TestPipelineDefaults(t *testing.T) {
	p := NewPipeline(NoopStore{})
	if cap(p.queue) != defaultQueueSize || p.batchSize != defaultBatchSize ||
		p.flushInterval != defaultFlushInterval || p.workers < 1 || p.sink != nil {
		t.Errorf("defaults: queue %d, batch %d, interval %v, workers %d, sink %v",
			cap(p.queue), p.batchSize, p.flushInterval, p.workers, p.sink)
	}
	hw5Shutdown(t, p)
}

func TestCountersAddDoesNotKeepTheBatch(t *testing.T) {
	c := hw5Counters(t)
	batch := []Click{{Code: "a", At: hw5At(2, 10, 0)}}
	c.Add(batch)
	batch[0].Code = "b" // the caller may reuse its slice once Add returns

	got, err := c.Top(context.Background(), hw5Whole, 5)
	if err != nil || len(got) != 1 || got[0] != (Total{"a", 1}) {
		t.Errorf("Top = %v, %v; want [{a 1}]", got, err)
	}
}

func TestCountersNonUTCTimes(t *testing.T) {
	c := hw5Counters(t)
	kyiv := time.FixedZone("UTC+2", 2*60*60)
	c.Add([]Click{{Code: "a", At: time.Date(2030, 1, 3, 1, 30, 0, 0, kyiv)}})

	got, err := c.Series(context.Background(), "a", hw5Whole, GranularityDay)
	if err != nil || len(got) != 1 || got[0] != (Bucket{hw5At(2, 0, 0), 1}) {
		t.Errorf("daily = %v, %v; want one bucket on 2 January UTC", got, err)
	}
}
