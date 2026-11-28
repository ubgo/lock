package lock_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ubgo/lock"
)

type plainHolder struct{ released int }

func (h *plainHolder) Release() error { h.released++; return nil }

type ctxHolder struct {
	plainHolder
	gotCtx context.Context
}

func (h *ctxHolder) ReleaseContext(ctx context.Context) error {
	h.gotCtx = ctx
	return nil
}

var errGone = errors.New("gone")

type lossHolder struct {
	plainHolder
	lost chan struct{}
}

func (h *lossHolder) Lost() <-chan struct{} { return h.lost }
func (h *lossHolder) Err() error {
	select {
	case <-h.lost:
		return errGone
	default:
		return nil
	}
}

func TestReleaseContextUsesContextReleaser(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "v")
	h := &ctxHolder{}
	if err := lock.ReleaseContext(ctx, h); err != nil {
		t.Fatal(err)
	}
	if h.gotCtx != ctx || h.released != 0 {
		t.Fatalf("ReleaseContext did not reach the holder's ReleaseContext (ctx %v, Release calls %d)", h.gotCtx, h.released)
	}
}

func TestReleaseContextFallsBackToRelease(t *testing.T) {
	h := &plainHolder{}
	if err := lock.ReleaseContext(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if h.released != 1 {
		t.Fatalf("Release calls = %d, want 1", h.released)
	}
}

func TestLostHelpers(t *testing.T) {
	if lock.Lost(&plainHolder{}) != nil || lock.LostErr(&plainHolder{}) != nil {
		t.Fatal("a holder without LossNotifier must give a nil channel and nil error")
	}
	h := &lossHolder{lost: make(chan struct{})}
	select {
	case <-lock.Lost(h):
		t.Fatal("Lost ready before the loss")
	default:
	}
	close(h.lost)
	select {
	case <-lock.Lost(h):
	default:
		t.Fatal("Lost not ready after the loss")
	}
	if !errors.Is(lock.LostErr(h), errGone) {
		t.Fatalf("LostErr = %v", lock.LostErr(h))
	}
}
