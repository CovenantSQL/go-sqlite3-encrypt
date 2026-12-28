//go:build cgo && !libsqlite3

package sqlite3

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
)

func TestLargestRowIDFull(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY, a); INSERT INTO t VALUES (9223372036854775807, 1)"); err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec("INSERT INTO t (a) VALUES (2)")
	if err == nil {
		id, _ := res.LastInsertId()
		t.Fatalf("got rowid %d, want an error", id)
	}
	var sqliteErr Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrFull {
		t.Errorf("got error %v, want SQLITE_FULL", err)
	}
	if _, err := db.Exec("INSERT INTO t VALUES (5, 2)"); err != nil {
		t.Errorf("insert with a rowid: %v", err)
	}
}

func TestDuplicateColumnNames(t *testing.T) {
	for _, test := range []struct {
		columns string
		want    []string
	}{
		{"1 a, 2 a, 3 a, 4 a, 5 a, 6 a, 7 a", []string{"a", "a:1", "a:2", "a:3", "a:4", "a:10", "a:11"}},
		// The first number for the last column, 11, is taken.
		{`1 a, 2 a, 3 a, 4 a, 5 a, 6 "a:11", 7 a`, []string{"a", "a:1", "a:2", "a:3", "a:4", "a:11", "a:18"}},
	} {
		db, err := sql.Open("sqlite3", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec("CREATE TABLE t AS SELECT " + test.columns); err != nil {
			t.Fatal(err)
		}
		for _, from := range []string{"t", "(SELECT " + test.columns + ")"} {
			rows, err := db.Query("SELECT * FROM " + from)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			got, err := rows.Columns()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("columns of %s: got %q, want %q", from, got, test.want)
			}
		}
	}
}
