package trace

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSpanSetAttrNilMap(t *testing.T) {
	sp := &Span{}
	sp.SetAttr("hello", "world")
	if sp.data.Attributes["hello"] != "world" {
		t.Fatalf("expected attribute hello=world, got %+v", sp.data.Attributes)
	}
}

type blockingExporter struct{ release chan struct{} }

func (b blockingExporter) Export(ctx context.Context, _ []SpanData) error {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return nil
}

func TestBatchProcessorFlushEdgeCases(t *testing.T) {
	// Flush on a stopped processor returns immediately.
	p := newBatchProcessor(blockingExporter{release: make(chan struct{})}, BatchConfig{}.withDefaults())
	if err := p.shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := p.flush(context.Background()); err != nil {
		t.Fatalf("flush after shutdown: %v", err)
	}

	// Flush accepted by the loop but the export outlives ctx.
	rel := make(chan struct{})
	p = newBatchProcessor(blockingExporter{release: rel}, BatchConfig{Interval: time.Hour}.withDefaults())
	p.enqueue(SpanData{Name: "x"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := p.flush(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline while export blocks, got %v", err)
	}
	close(rel)
	if err := p.shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := (BatchConfig{MaxQueue: 5, MaxBatch: 50}).withDefaults(); c.MaxBatch != 5 {
		t.Fatalf("MaxBatch must be capped by MaxQueue: %+v", c)
	}
}
