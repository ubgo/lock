package pgleaselock

import (
	"strings"
	"testing"
)

// TestConstraintName holds constraintName to the name Postgres gives an
// unnamed CHECK on column fence: whole when it fits in 63 bytes, else the
// longer of table and column cut first. The 63-byte case is measured on a
// server by TestMigrate_TheReleasedTableIsAdopted.
func TestConstraintName(t *testing.T) {
	cases := []struct{ table, want string }{
		{"ubgo_lock_leases", "ubgo_lock_leases_fence_check"},
		{strings.Repeat("a", 51), strings.Repeat("a", 51) + "_fence_check"},
		{strings.Repeat("a", 52), strings.Repeat("a", 51) + "_fence_check"},
		{strings.Repeat("a", 63), strings.Repeat("a", 51) + "_fence_check"},
	}
	for _, c := range cases {
		got := constraintName(c.table, "fence", "check")
		if got != c.want || len(got) > pgNameMax {
			t.Errorf("constraintName(%d bytes) = %q, want %q", len(c.table), got, c.want)
		}
	}
	// Both parts are cut, the longer first, when the column is long too.
	if got, want := constraintName(strings.Repeat("t", 40), strings.Repeat("c", 40), "check"), strings.Repeat("t", 28)+"_"+strings.Repeat("c", 28)+"_check"; got != want {
		t.Errorf("both long: got %q, want %q", got, want)
	}
}

// TestOwnerName is the owner each configured table records its rows
// under: Owner for the default table, else Owner@<table as configured>.
func TestOwnerName(t *testing.T) {
	cases := map[string]string{
		DefaultTable:              Owner,
		"leases":                  Owner + "@leases",
		"app.leases":              Owner + "@app.leases",
		"public.ubgo_lock_leases": Owner + "@public.ubgo_lock_leases",
	}
	for table, want := range cases {
		cfg := defaultConfig()
		cfg.table = table
		if got := ownerName(cfg); got != want {
			t.Errorf("ownerName(%q) = %q, want %q", table, got, want)
		}
	}
}
