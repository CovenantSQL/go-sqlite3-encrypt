//go:build cgo && !libsqlite3

package sqlite3

import (
	"database/sql"
	"errors"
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
