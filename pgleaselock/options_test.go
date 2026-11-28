package pgleaselock

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// These tests need no database.

func TestQuoteTable(t *testing.T) {
	ok := map[string]string{
		"ubgo_lock_leases": `"ubgo_lock_leases"`,
		"app.leases":       `"app"."leases"`,
		"Leases_2":         `"Leases_2"`,
	}
	for in, want := range ok {
		got, err := quoteTable(in)
		if err != nil || got != want {
			t.Errorf("quoteTable(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{"", "a.b.c", "1abc", `x"; DROP TABLE y; --`, "has space", "a.", strings.Repeat("a", 64)}
	for _, in := range bad {
		if _, err := quoteTable(in); err == nil {
			t.Errorf("quoteTable(%q) must fail", in)
		}
	}
}

func TestValidate(t *testing.T) {
	base := defaultConfig()
	cases := []struct {
		name string
		opts []Option
		ok   bool
	}{
		{"defaults", nil, true},
		{"zero ttl", []Option{WithTTL(0)}, false},
		{"sub-microsecond ttl", []Option{WithTTL(time.Nanosecond)}, false},
		{"renew shorter than ttl", []Option{WithTTL(time.Second), WithRenewInterval(300 * time.Millisecond)}, true},
		{"renew equal to ttl", []Option{WithTTL(time.Second), WithRenewInterval(time.Second)}, false},
		{"negative renew", []Option{WithRenewInterval(-time.Second)}, false},
		{"bad table", []Option{WithTable("a b")}, false},
	}
	for _, c := range cases {
		err := applyOptions(base, c.opts).validate()
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
	}
	if got := applyOptions(base, []Option{WithMaxConcurrent(0)}).maxConcurrent; got != 1 {
		t.Errorf("WithMaxConcurrent(0) = %d, want 1", got)
	}
}

func TestInvalidSettingsFailBeforeTouchingDB(t *testing.T) {
	// A nil *sql.DB would panic if Acquire reached the database.
	var db *sql.DB
	if _, err := New(db, "x", WithTTL(0)).Acquire(context.Background()); err == nil {
		t.Fatal("Acquire with TTL 0 must fail")
	}
	if _, err := NewFactory(db, WithTable("bad name")).AcquireAll(context.Background(), []string{"x"}); err == nil {
		t.Fatal("AcquireAll with a bad table must fail")
	}
	if err := Migrate(context.Background(), db, WithTable("bad name")); err == nil {
		t.Fatal("Migrate with a bad table must fail")
	}
}

func TestSortedKeys(t *testing.T) {
	got := strings.Join(sortedKeys([]string{"b", "a", "c", "a", "b"}), ",")
	if got != "a,b,c" {
		t.Fatalf("sortedKeys = %s", got)
	}
}

func TestClassify(t *testing.T) {
	now := time.Now()
	live := sql.NullTime{Time: now.Add(time.Minute), Valid: true}
	past := sql.NullTime{Time: now.Add(-time.Minute), Valid: true}
	cases := []struct {
		name string
		s    rowState
		want error
	}{
		{"live and ours", rowState{exists: true, fence: 3, expiresAt: live, now: now}, nil},
		{"no row", rowState{}, ErrLockLost},
		{"fence moved", rowState{exists: true, fence: 4, expiresAt: live, now: now}, ErrLockLost},
		{"expired", rowState{exists: true, fence: 3, expiresAt: past, now: now}, ErrLeaseExpired},
		{"released", rowState{exists: true, fence: 3, now: now}, ErrLeaseExpired},
	}
	for _, c := range cases {
		err := classify("k", 3, c.s)
		if c.want == nil {
			if err != nil {
				t.Errorf("%s: got %v", c.name, err)
			}
			continue
		}
		le, ok := err.(*LeaseError)
		if !ok || le.Err != c.want { //nolint:errorlint // exact sentinel check
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}
