package pgleaselock

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// Group is a set of leases taken together by [Factory.AcquireAll],
// ordered by key. Methods that touch several rows (VerifyTx, Extend,
// Release) visit them in that sorted order, so two callers working on
// overlapping key sets lock rows in the same order and cannot
// deadlock.
type Group struct {
	holders  []*Holder
	lost     chan struct{}
	lostOnce sync.Once
}

// Holders returns the leases in key order.
func (g *Group) Holders() []*Holder {
	return append([]*Holder(nil), g.holders...)
}

// Keys returns the lease keys in sorted order.
func (g *Group) Keys() []string {
	keys := make([]string, len(g.holders))
	for i, h := range g.holders {
		keys[i] = h.key
	}
	return keys
}

// Holder returns the lease for key, or nil.
func (g *Group) Holder(key string) *Holder {
	for _, h := range g.holders {
		if h.key == key {
			return h
		}
	}
	return nil
}

// VerifyTx runs [Holder.VerifyTx] for every lease in key order inside
// tx and returns the first error. On nil, every lease row is locked
// FOR SHARE until tx ends.
func (g *Group) VerifyTx(ctx context.Context, tx *sql.Tx) error {
	for _, h := range g.holders {
		if err := h.VerifyTx(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

// Extend extends every lease in key order and returns the first error.
func (g *Group) Extend(ctx context.Context) error {
	for _, h := range g.holders {
		if err := h.Extend(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Release releases every lease and joins their errors. Like
// [Holder.Release] it runs on its own bounded background context.
func (g *Group) Release() error {
	return g.ReleaseContext(context.Background())
}

// ReleaseContext releases every lease with [Holder.ReleaseContext]:
// each release runs on a detached, bounded context, so an ended ctx
// still frees every lease.
func (g *Group) ReleaseContext(ctx context.Context) error {
	errs := make([]error, 0, len(g.holders))
	for _, h := range g.holders {
		errs = append(errs, h.ReleaseContext(ctx))
	}
	return errors.Join(errs...)
}

// Lost returns a channel closed when any lease in the group is lost
// (see [Holder.Lost]).
func (g *Group) Lost() <-chan struct{} {
	g.lostOnce.Do(func() {
		var once sync.Once
		for _, h := range g.holders {
			go func(h *Holder) {
				select {
				case <-h.lost:
					once.Do(func() { close(g.lost) })
				case <-h.releasedCh:
				}
			}(h)
		}
	})
	return g.lost
}

// Err returns the first lease's [Holder.Err] that is set, or nil.
func (g *Group) Err() error {
	for _, h := range g.holders {
		if err := h.Err(); err != nil {
			return err
		}
	}
	return nil
}
