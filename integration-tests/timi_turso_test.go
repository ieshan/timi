package main

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ieshan/timi"
	_ "github.com/mattn/go-sqlite3"
	_ "turso.tech/database/tursogo"
)

// TestTurso exercises timi.Time against the Turso embedded engine
// (turso.tech/database/tursogo). Unlike mattn/go-sqlite3, the turso driver
// serializes time.Time arguments as RFC3339Nano — timi.Time.Value returns
// canonical SQLTimeFormat text so both engines store identical bytes for
// the same instant.
func TestTurso(t *testing.T) {
	db, err := sql.Open("turso", ":memory:")
	if err != nil {
		t.Fatalf("Failed to open Turso: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	t.Run("CanonicalWireFormat", func(t *testing.T) {
		if _, err := db.Exec("CREATE TABLE wire_test (id INTEGER PRIMARY KEY, val TEXT)"); err != nil {
			t.Fatalf("Failed to create table: %v", err)
		}

		testCases := []struct {
			name     string
			input    timi.Time
			expected string
		}{
			{"fractional", timi.Date(2024, 1, 15, 10, 30, 45, 123456000, time.UTC), "2024-01-15 10:30:45.123456+00:00"},
			{"nanos", timi.Date(2024, 1, 15, 10, 30, 45, 123456789, time.UTC), "2024-01-15 10:30:45.123456789+00:00"},
			{"no fraction", timi.Date(2024, 1, 15, 10, 30, 45, 0, time.UTC), "2024-01-15 10:30:45+00:00"},
			{"sentinel", timi.Date(3000, 12, 31, 1, 1, 1, 0, time.UTC), "3000-12-31 01:01:01+00:00"},
		}

		for _, tc := range testCases {
			res, err := db.Exec("INSERT INTO wire_test (val) VALUES (?)", tc.input)
			if err != nil {
				t.Fatalf("%s: insert failed: %v", tc.name, err)
			}
			id, _ := res.LastInsertId()

			var raw string
			if err := db.QueryRow("SELECT val FROM wire_test WHERE id = ?", id).Scan(&raw); err != nil {
				t.Fatalf("%s: raw scan failed: %v", tc.name, err)
			}
			if raw != tc.expected {
				t.Errorf("%s: stored bytes %q, expected canonical %q", tc.name, raw, tc.expected)
			}

			var scanned timi.Time
			if err := db.QueryRow("SELECT val FROM wire_test WHERE id = ?", id).Scan(&scanned); err != nil {
				t.Fatalf("%s: scan failed: %v", tc.name, err)
			}
			if !scanned.Equal(tc.input) {
				t.Errorf("%s: round trip mismatch: expected %v, got %v", tc.name, tc.input, scanned)
			}
			if scanned.Time.Location() != time.UTC {
				t.Errorf("%s: expected UTC, got %v", tc.name, scanned.Time.Location())
			}
		}
	})

	t.Run("SentinelEquality", func(t *testing.T) {
		// adi-style soft-delete sentinel: a far-future timestamp filtered by
		// a SQL literal. The bound value must byte-match the literal.
		if _, err := db.Exec("CREATE TABLE sentinel_test (id INTEGER PRIMARY KEY, deleted_at DATETIME NOT NULL)"); err != nil {
			t.Fatalf("Failed to create table: %v", err)
		}
		sentinel := timi.Date(3000, 12, 31, 1, 1, 1, 0, time.UTC)
		if _, err := db.Exec("INSERT INTO sentinel_test (deleted_at) VALUES (?)", sentinel); err != nil {
			t.Fatalf("insert failed: %v", err)
		}
		deleted := timi.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		if _, err := db.Exec("INSERT INTO sentinel_test (deleted_at) VALUES (?)", deleted); err != nil {
			t.Fatalf("insert failed: %v", err)
		}

		var live int
		if err := db.QueryRow("SELECT COUNT(*) FROM sentinel_test WHERE deleted_at = '3000-12-31 01:01:01+00:00'").Scan(&live); err != nil {
			t.Fatalf("literal equality query failed: %v", err)
		}
		if live != 1 {
			t.Errorf("Expected 1 live row matching the sentinel literal, got %d", live)
		}

		var bound int
		if err := db.QueryRow("SELECT COUNT(*) FROM sentinel_test WHERE deleted_at = ?", sentinel).Scan(&bound); err != nil {
			t.Fatalf("bound equality query failed: %v", err)
		}
		if bound != 1 {
			t.Errorf("Expected 1 live row matching the bound sentinel, got %d", bound)
		}

		// A partial unique index over the literal sentinel must see the row.
		if _, err := db.Exec("CREATE UNIQUE INDEX sentinel_live ON sentinel_test (id) WHERE deleted_at = '3000-12-31 01:01:01+00:00'"); err != nil {
			t.Fatalf("partial index creation failed: %v", err)
		}
	})

	t.Run("Ordering", func(t *testing.T) {
		if _, err := db.Exec("CREATE TABLE ordering_test (id INTEGER PRIMARY KEY, val DATETIME)"); err != nil {
			t.Fatalf("Failed to create table: %v", err)
		}
		times := []timi.Time{
			timi.Date(2030, 12, 31, 23, 59, 59, 0, time.UTC),
			timi.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
			timi.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC),
		}
		for _, tm := range times {
			if _, err := db.Exec("INSERT INTO ordering_test (val) VALUES (?)", tm); err != nil {
				t.Fatalf("insert failed: %v", err)
			}
		}

		rows, err := db.Query("SELECT val FROM ordering_test ORDER BY val ASC")
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
		defer func() { _ = rows.Close() }()

		var got []timi.Time
		for rows.Next() {
			var tm timi.Time
			if err := rows.Scan(&tm); err != nil {
				t.Fatalf("scan failed: %v", err)
			}
			got = append(got, tm)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows iteration failed: %v", err)
		}
		if len(got) != 3 || !got[0].Equal(times[1]) || !got[1].Equal(times[2]) || !got[2].Equal(times[0]) {
			t.Errorf("Lexical ordering mismatch, got %v", got)
		}
	})

	t.Run("NullAndEmpty", func(t *testing.T) {
		var nullVal timi.Time
		if err := db.QueryRow("SELECT NULL").Scan(&nullVal); err != nil {
			t.Fatalf("NULL scan failed: %v", err)
		}
		if !nullVal.IsNull() {
			t.Errorf("NULL should scan as null")
		}

		res, err := db.Exec("INSERT INTO wire_test (val) VALUES (?)", timi.NilTime)
		if err != nil {
			t.Fatalf("NilTime insert failed: %v", err)
		}
		id, _ := res.LastInsertId()
		var scanned timi.Time
		if err := db.QueryRow("SELECT val FROM wire_test WHERE id = ?", id).Scan(&scanned); err != nil {
			t.Fatalf("NilTime scan failed: %v", err)
		}
		if !scanned.IsNull() {
			t.Errorf("NilTime should round-trip as null, got %v", scanned)
		}
	})

	t.Run("DatetimeDecltypeScan", func(t *testing.T) {
		// On DATETIME-declared columns turso parses TEXT back into
		// time.Time itself; the canonical format must be recognized.
		var rt time.Time
		if err := db.QueryRow("SELECT deleted_at FROM sentinel_test WHERE deleted_at = '3000-12-31 01:01:01+00:00'").Scan(&rt); err != nil {
			t.Fatalf("decltype time.Time scan failed: %v", err)
		}
		if !rt.Equal(time.Date(3000, 12, 31, 1, 1, 1, 0, time.UTC)) {
			t.Errorf("Expected 3000-12-31 01:01:01 UTC, got %v", rt)
		}
	})

	t.Run("ExpressionValues", func(t *testing.T) {
		var now timi.Time
		if err := db.QueryRow("SELECT datetime('now')").Scan(&now); err != nil {
			t.Fatalf("datetime('now') scan failed: %v", err)
		}
		if now.IsNull() {
			t.Errorf("datetime('now') should not be null")
		}
	})

	t.Run("TimeTimeContrast", func(t *testing.T) {
		// A bare time.Time argument documents why Value emits text: turso
		// binds time.Time as RFC3339, which does not byte-match the
		// canonical format mattn writes — the original incompatibility.
		var raw string
		if err := db.QueryRow("SELECT CAST(? AS TEXT)", time.Date(2024, 1, 15, 10, 30, 45, 0, time.UTC)).Scan(&raw); err != nil {
			t.Fatalf("time.Time bind failed: %v", err)
		}
		if !strings.Contains(raw, "T") {
			t.Errorf("Expected RFC3339-style bytes from time.Time bind, got %q", raw)
		}
	})
}

// TestTursoMattnByteCompat proves the same timi.Time serializes to
// identical bytes under turso and mattn/go-sqlite3, and that each driver
// can read what the other wrote — the original failure mode behind
// models.Time's custom Value.
func TestTursoMattnByteCompat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compat.db")

	write := func(t *testing.T, driver, dsn string, val timi.Time) {
		db, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatalf("%s: open failed: %v", driver, err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.Exec("CREATE TABLE IF NOT EXISTS compat (val DATETIME)"); err != nil {
			t.Fatalf("%s: create table failed: %v", driver, err)
		}
		if _, err := db.Exec("INSERT INTO compat (val) VALUES (?)", val); err != nil {
			t.Fatalf("%s: insert failed: %v", driver, err)
		}
	}

	rawAll := func(t *testing.T, driver, dsn string) []string {
		db, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatalf("%s: open failed: %v", driver, err)
		}
		defer func() { _ = db.Close() }()
		rows, err := db.Query("SELECT CAST(val AS TEXT) FROM compat")
		if err != nil {
			t.Fatalf("%s: query failed: %v", driver, err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatalf("%s: scan failed: %v", driver, err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: rows iteration failed: %v", driver, err)
		}
		return out
	}

	val := timi.Date(2024, 1, 15, 10, 30, 45, 123456000, time.UTC)
	write(t, "turso", path, val)
	write(t, "sqlite3", path, val)

	for _, driver := range []string{"turso", "sqlite3"} {
		raw := rawAll(t, driver, path)
		for i, s := range raw {
			if s != "2024-01-15 10:30:45.123456+00:00" {
				t.Errorf("%s: row %d stored as %q, expected canonical %q", driver, i, s, "2024-01-15 10:30:45.123456+00:00")
			}
		}
	}

	// Reading through database/sql with either driver yields the same time.
	for _, driver := range []string{"turso", "sqlite3"} {
		db, err := sql.Open(driver, path)
		if err != nil {
			t.Fatalf("%s: open failed: %v", driver, err)
		}
		var scanned timi.Time
		err = db.QueryRow("SELECT val FROM compat LIMIT 1").Scan(&scanned)
		_ = db.Close()
		if err != nil {
			t.Fatalf("%s: scan failed: %v", driver, err)
		}
		if !scanned.Equal(val) {
			t.Errorf("%s: expected %v, got %v", driver, val, scanned)
		}
	}
}
