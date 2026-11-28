package pgleaselock

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunReleaseWithEndedContextStillReleases(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var got context.Context
	err := runRelease(ctx, func(rctx context.Context) error {
		got = rctx
		return rctx.Err()
	})
	if err != nil {
		t.Fatalf("release saw an ended context: %v", err)
	}
	if dl, ok := got.Deadline(); !ok || time.Until(dl) > releaseTimeout {
		t.Fatalf("release context deadline = %v %v, want within %v", dl, ok, releaseTimeout)
	}
}

func TestRunReleaseStopsWaitingWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		<-started
		cancel()
	}()
	err := runRelease(ctx, func(rctx context.Context) error {
		close(started)
		time.Sleep(50 * time.Millisecond)
		finished <- rctx.Err()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runRelease = %v, want context.Canceled", err)
	}
	if rerr := <-finished; rerr != nil {
		t.Fatalf("background release saw %v; it must run to the end", rerr)
	}
}
