package pgleaselock

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// DefaultTable is the table name used when [WithTable] is not given.
const DefaultTable = "ubgo_lock_leases"

// DefaultTTL is the lease duration used when [WithTTL] is not given.
const DefaultTTL = 30 * time.Second

// Option configures a [Lock], a [Factory], or a single Acquire /
// WithLock call. Per-call options override the defaults they are
// applied on top of.
type Option func(*config)

type config struct {
	table         string           // lease table, optionally schema-qualified
	ttl           time.Duration    // lease duration
	renewInterval time.Duration    // 0 == no auto-renew
	clock         func() time.Time // nil == database clock
	owner         string           // stored in the owner column
	maxConcurrent int              // 1 == singleton, n>1 == semaphore
	observe       observeOptions
}

func defaultConfig() config {
	return config{
		table:         DefaultTable,
		ttl:           DefaultTTL,
		owner:         defaultOwner(),
		maxConcurrent: 1,
	}
}

func applyOptions(base config, opts []Option) config {
	cfg := base
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// validate checks the settings that would otherwise fail at the
// database or silently misbehave.
func (c config) validate() error {
	if c.ttl < time.Microsecond {
		return fmt.Errorf("pgleaselock: TTL must be at least 1µs, got %v", c.ttl)
	}
	if c.renewInterval < 0 {
		return fmt.Errorf("pgleaselock: renew interval must be >= 0, got %v", c.renewInterval)
	}
	if c.renewInterval > 0 && c.renewInterval >= c.ttl {
		return fmt.Errorf("pgleaselock: renew interval %v must be shorter than the TTL %v", c.renewInterval, c.ttl)
	}
	if _, err := quoteTable(c.table); err != nil {
		return err
	}
	return nil
}

// now returns the injected clock's time, or nil so SQL falls back to
// clock_timestamp() on the database.
func (c config) now() any {
	if c.clock == nil {
		return nil
	}
	return c.clock()
}

// WithTable sets the lease table. Default [DefaultTable]
// ("ubgo_lock_leases"). A schema-qualified name ("app.lock_leases")
// is allowed; the schema must already exist. Each part must be a
// plain identifier (letters, digits, underscore; not starting with a
// digit; at most 63 bytes) and is quoted exactly as given, so case
// matters.
//
// Every process sharing locks must use the same table; it is a
// deploy-time constant.
func WithTable(name string) Option {
	return func(c *config) { c.table = name }
}

// WithTTL sets the lease duration. Default 30s. If the holder dies
// (or pauses) for longer than the TTL, the lease expires and another
// caller can take it, with fence+1.
//
// Size it longer than the longest pause you want to survive; for work
// longer than the TTL, call [Holder.Extend] or set
// [WithRenewInterval].
func WithTTL(d time.Duration) Option {
	return func(c *config) { c.ttl = d }
}

// WithRenewInterval turns on auto-renew: the Holder extends its lease
// every d until Release. 0 (the default) turns it off. d must be
// shorter than the TTL; a third of the TTL is a good start.
//
// A renew that finds the lease lost or expired stops, and the Holder's
// [Holder.Lost] channel closes with [Holder.Err] set. Transient errors
// (network, timeout) are retried on the next tick. Auto-renew keeps no
// connection between ticks.
func WithRenewInterval(d time.Duration) Option {
	return func(c *config) { c.renewInterval = d }
}

// WithClock replaces the database clock with fn for computing and
// comparing expiry. For tests that need to move time forward without
// sleeping. Every process sharing a table must use the same clock;
// production code should leave the default (the database clock, so
// application hosts' clock skew does not matter).
func WithClock(fn func() time.Time) Option {
	return func(c *config) { c.clock = fn }
}

// WithOwner sets the text stored in the owner column on Acquire, for
// operators reading the table. Default "<hostname>:<pid>". It has no
// effect on correctness: the fence identifies the holder.
func WithOwner(owner string) Option {
	return func(c *config) { c.owner = owner }
}

// WithMaxConcurrent enables semaphore mode: up to n holders may hold
// the name at once. Default 1 (singleton). Values < 1 are clamped to 1.
//
// Each slot is its own row, "<name>:<slot>" for slot 0..n-1, with its
// own fence; Acquire returns the first free slot. Every caller of the
// same name must pass the same n. Not supported by
// [Factory.AcquireAll].
func WithMaxConcurrent(n int) Option {
	return func(c *config) {
		if n < 1 {
			n = 1
		}
		c.maxConcurrent = n
	}
}

func defaultOwner() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	return host + ":" + strconv.Itoa(os.Getpid())
}

// slotKey is the row name for slot in semaphore mode, or name itself
// in singleton mode.
func slotKey(name string, slot, maxConcurrent int) string {
	if maxConcurrent <= 1 {
		return name
	}
	return name + ":" + strconv.Itoa(slot)
}
