package redislock_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/ubgo/lock/redislock"
)

// target is one Redis to run a test against: miniredis always, and a
// real server when REDISLOCK_TEST_ADDR is set (host:port; the database
// is REDISLOCK_TEST_DB, default 15). Every key a test writes on the
// real server lives under its own random prefix and is deleted after.
type target struct {
	name   string
	rdb    *redis.Client
	prefix string
}

func targets(t *testing.T) []target {
	t.Helper()
	mr := miniredis.RunT(t)
	mini := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = mini.Close() })
	out := []target{{name: "miniredis", rdb: mini, prefix: "redislock"}}

	addr := os.Getenv("REDISLOCK_TEST_ADDR")
	if addr == "" {
		return out
	}
	db := 15
	if v := os.Getenv("REDISLOCK_TEST_DB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			t.Fatalf("REDISLOCK_TEST_DB: %v", err)
		}
		db = n
	}
	live := redis.NewClient(&redis.Options{Addr: addr, DB: db})
	if err := live.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("REDISLOCK_TEST_ADDR=%s: %v", addr, err)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	prefix := "redislock-test-" + hex.EncodeToString(b[:])
	t.Cleanup(func() {
		ctx := context.Background()
		iter := live.Scan(ctx, 0, prefix+":*", 0).Iterator()
		for iter.Next(ctx) {
			_ = live.Del(ctx, iter.Val()).Err()
		}
		_ = live.Close()
	})
	return append(out, target{name: "redis", rdb: live, prefix: prefix})
}

func exists(t *testing.T, rdb *redis.Client, key string) bool {
	t.Helper()
	n, err := rdb.Exists(context.Background(), key).Result()
	if err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// Before the fix the AsLocker adapter released with the context passed
// to Acquire; once that ended the release failed and the key stayed
// until its TTL.
func TestAdapterReleaseAfterAcquireContextEnded(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			f := redislock.NewFactory(tg.rdb, redislock.WithKeyPrefix(tg.prefix), redislock.WithTTL(time.Minute))
			ctx, cancel := context.WithCancel(context.Background())
			h, err := f.AsLocker().Acquire(ctx, "job")
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := h.Release(); err != nil {
				t.Fatalf("Release after the Acquire context ended: %v", err)
			}
			if exists(t, tg.rdb, tg.prefix+":job") {
				t.Fatal("lock key still set after Release")
			}
		})
	}
}

// ReleaseContext with a context that has already ended still frees the
// lock (on a short detached context) and reports the real result.
func TestReleaseContextWithEndedContextFreesLock(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			f := redislock.NewFactory(tg.rdb, redislock.WithKeyPrefix(tg.prefix), redislock.WithTTL(time.Minute))
			h, err := f.Acquire(context.Background(), "job")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := h.ReleaseContext(ctx); err != nil {
				t.Fatalf("ReleaseContext(ended ctx) = %v", err)
			}
			if exists(t, tg.rdb, tg.prefix+":job") {
				t.Fatal("lock key still set after ReleaseContext")
			}
		})
	}
}

// A job that ran until its deadline: WithLock must still free the lock.
func TestWithLockReleasesAfterDeadline(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			f := redislock.NewFactory(tg.rdb, redislock.WithKeyPrefix(tg.prefix), redislock.WithTTL(time.Minute))
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			err := f.WithLock(ctx, "job", func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("WithLock = %v, want the job's DeadlineExceeded", err)
			}
			h, err := f.Acquire(context.Background(), "job")
			if err != nil {
				t.Fatalf("Acquire after WithLock hit its deadline = %v (lock left held)", err)
			}
			_ = h.Release()
		})
	}
}

// The fence counter has no TTL but can still be lost (eviction, flush,
// failover before replication). Before the fix the next token was 1
// again; now it is seeded from the server clock and stays above every
// earlier token.
func TestTokenRisesAfterFenceKeyLoss(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			f := redislock.NewFactory(tg.rdb, redislock.WithKeyPrefix(tg.prefix))
			var last uint64
			for i := 0; i < 3; i++ {
				h, err := f.Acquire(context.Background(), "job")
				if err != nil {
					t.Fatal(err)
				}
				if h.Token() <= last {
					t.Fatalf("token %d after %d", h.Token(), last)
				}
				last = h.Token()
				_ = h.Release()
			}
			if err := tg.rdb.Del(context.Background(), tg.prefix+":job:fence").Err(); err != nil {
				t.Fatal(err)
			}
			h, err := f.Acquire(context.Background(), "job")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Release() }()
			if h.Token() <= last {
				t.Fatalf("token after the fence key was lost = %d, want > %d", h.Token(), last)
			}
		})
	}
}

// Before the fix a failed INCR still returned a Holder with Token 0.
func TestAcquireFailsWithoutToken(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			f := redislock.NewFactory(tg.rdb, redislock.WithKeyPrefix(tg.prefix))
			fence := tg.prefix + ":job:fence"
			if err := tg.rdb.Set(context.Background(), fence, "not-a-number", 0).Err(); err != nil {
				t.Fatal(err)
			}
			h, err := f.Acquire(context.Background(), "job")
			if err == nil {
				_ = h.Release()
				t.Fatalf("Acquire succeeded with token %d", h.Token())
			}
			if errors.Is(err, redislock.ErrLocked) {
				t.Fatalf("Acquire = %v, want a fence error", err)
			}
			if exists(t, tg.rdb, tg.prefix+":job") {
				t.Fatal("lock key left set after the failed Acquire")
			}
		})
	}
}

// Extend that finds the lock gone closes Lost and sets Err.
func TestLostClosesWhenExtendFindsLockGone(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			f := redislock.NewFactory(tg.rdb, redislock.WithKeyPrefix(tg.prefix))
			h, err := f.Acquire(context.Background(), "job")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Release() }()
			select {
			case <-h.Lost():
				t.Fatal("Lost closed while held")
			default:
			}
			if err := tg.rdb.Del(context.Background(), h.Key()).Err(); err != nil {
				t.Fatal(err)
			}
			if err := h.Extend(context.Background()); !errors.Is(err, redislock.ErrLockLost) {
				t.Fatalf("Extend = %v, want ErrLockLost", err)
			}
			select {
			case <-h.Lost():
			case <-time.After(time.Second):
				t.Fatal("Lost not closed after Extend found the lock gone")
			}
			if !errors.Is(h.Err(), redislock.ErrLockLost) {
				t.Fatalf("Err = %v", h.Err())
			}
		})
	}
}
