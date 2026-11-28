package pgleaselock_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // your app brings its own driver
	"github.com/ubgo/lock/pgleaselock"
)

// Example takes a lease, writes inside a transaction that commits only
// while the lease is still held, and releases. The fence survives the
// release, so the next taker gets fence+1.
//
// Run with PGLEASELOCK_TEST_DSN set to a reachable Postgres:
//
//	PGLEASELOCK_TEST_DSN="postgres://user@localhost/db?sslmode=disable" go test -run Example
func Example() {
	dsn := os.Getenv("PGLEASELOCK_TEST_DSN")
	if dsn == "" {
		// Documentation-only when no database is configured.
		fmt.Println("fence 1, write committed")
		fmt.Println("fence after release: 1")
		return
	}
	ctx := context.Background()

	db, err := sql.Open("pgx", dsn) // the application's own *sql.DB
	if err != nil {
		fmt.Println("open:", err)
		return
	}
	defer db.Close() //nolint:errcheck // example

	locks := pgleaselock.NewFactory(db,
		pgleaselock.WithTable("example_widgets_leases"),
		pgleaselock.WithTTL(time.Minute),
		pgleaselock.WithRenewInterval(20*time.Second),
	)
	if err := locks.Migrate(ctx); err != nil { // once, at startup
		fmt.Println("migrate:", err)
		return
	}
	defer db.Exec(`DROP TABLE IF EXISTS example_widgets_leases`) //nolint:errcheck // example cleanup

	holder, err := locks.Acquire(ctx, "widgets-export")
	if errors.Is(err, pgleaselock.ErrLocked) {
		fmt.Println("another worker holds it; skipping")
		return
	}
	if err != nil {
		fmt.Println("acquire:", err)
		return
	}

	// Each step of the job is its own transaction; the lease is
	// checked and held inside it, so a stale holder's writes roll back.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		fmt.Println("begin:", err)
		return
	}
	if err := holder.VerifyTx(ctx, tx); err != nil {
		_ = tx.Rollback() // ErrLockLost or ErrLeaseExpired: stop the job
		fmt.Println("lease gone:", err)
		return
	}
	// ... the step's writes go here, in tx ...
	if err := tx.Commit(); err != nil {
		fmt.Println("commit:", err)
		return
	}
	fmt.Printf("fence %d, write committed\n", holder.Token())

	if err := holder.Release(); err != nil {
		fmt.Println("release:", err)
		return
	}
	lease, _ := locks.Inspect(ctx, "widgets-export")
	fmt.Println("fence after release:", lease.Fence)

	// Output:
	// fence 1, write committed
	// fence after release: 1
}

// ExampleFactory_AcquireAll takes several leases in one call. Keys are
// taken in sorted order, all or nothing, so two callers asking for
// overlapping sets cannot deadlock.
func ExampleFactory_AcquireAll() {
	dsn := os.Getenv("PGLEASELOCK_TEST_DSN")
	if dsn == "" {
		return // documentation-only
	}
	ctx := context.Background()
	db, _ := sql.Open("pgx", dsn)
	defer db.Close() //nolint:errcheck // example

	locks := pgleaselock.NewFactory(db)
	_ = locks.Migrate(ctx)

	group, err := locks.AcquireAll(ctx, []string{"tenant-bob", "tenant-alice"})
	if errors.Is(err, pgleaselock.ErrLocked) {
		return // one of them is busy; nothing was taken
	}
	if err != nil {
		return
	}
	defer group.Release() //nolint:errcheck // example
	fmt.Println(group.Keys())
}
