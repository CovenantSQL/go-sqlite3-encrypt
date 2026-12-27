//go:build cgo && !libsqlite3

package sqlite3

import (
	"context"
	"database/sql"
	"testing"
)

func TestResetChanges(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "CREATE TABLE t (a); INSERT INTO t VALUES (1), (2)"); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	check := func(wantRowID, wantChanges, wantTotal int) {
		t.Helper()
		var rowID, changes, total int
		if err := tx.QueryRow("SELECT last_insert_rowid(), changes(), total_changes()").Scan(&rowID, &changes, &total); err != nil {
			t.Fatal(err)
		}
		if rowID != wantRowID || changes != wantChanges || total != wantTotal {
			t.Errorf("last_insert_rowid(), changes(), total_changes() = %d, %d, %d, want %d, %d, %d",
				rowID, changes, total, wantRowID, wantChanges, wantTotal)
		}
	}
	check(2, 2, 2)
	if err := conn.Raw(func(c any) error {
		c.(*SQLiteConn).ResetChanges()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(0, 0, 2)
	// Exec takes both results from the connection, also for a statement
	// that sets neither.
	res, err := tx.Exec("CREATE TABLE u (a)")
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 0 {
		t.Errorf("RowsAffected() = %d after CREATE TABLE, want 0", n)
	}
	if id, _ := res.LastInsertId(); id != 0 {
		t.Errorf("LastInsertId() = %d after CREATE TABLE, want 0", id)
	}
	if _, err := tx.Exec("INSERT INTO t VALUES (3)"); err != nil {
		t.Fatal(err)
	}
	check(3, 1, 3)
}

func TestResetChangesClosed(t *testing.T) {
	c, err := (&SQLiteDriver{}).Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c.(*SQLiteConn).ResetChanges()
}
