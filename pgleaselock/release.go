package pgleaselock

import (
	"context"
	"fmt"
	"time"
)

// releaseTimeout bounds every release. It is the library-wide value
// (github.com/ubgo/lock ReleaseTimeout), repeated here so this module
// builds against the root module's older tags.
const releaseTimeout = 5 * time.Second

// runRelease applies the library-wide release rule (see the root
// package's ReleaseTimeout): the release runs on a context detached
// from ctx (values kept, cancellation dropped) and bounded by
// releaseTimeout, so a caller whose context has already ended still
// frees the lock. If ctx is already done, or can never end, runRelease
// waits for the release and returns its result. If ctx ends while the
// release runs, runRelease returns ctx.Err() and the release finishes
// in the background.
func runRelease(ctx context.Context, release func(context.Context) error) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	if ctx.Done() == nil || ctx.Err() != nil {
		defer cancel()
		return release(rctx)
	}
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- release(rctx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		select {
		case err := <-done:
			return err
		default:
		}
		return fmt.Errorf("pgleaselock: stopped waiting for release (it continues in the background): %w", ctx.Err())
	}
}
