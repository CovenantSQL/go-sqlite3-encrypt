//go:build cgo

package sqlite3

import (
	"database/sql/driver"
	"io"
	"testing"
)

// Closing the rows of earlier queries of a prepared statement must not start the
// last one again.
func TestCloseRowsOfEarlierQueries(t *testing.T) {
	conn := openContextTestConn(t)
	if _, err := conn.Exec("CREATE TABLE t (a)", nil); err != nil {
		t.Fatal(err)
	}
	stmt, err := conn.Prepare("INSERT INTO t VALUES (?) RETURNING a")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	var rows [3]driver.Rows
	for i := range rows {
		if rows[i], err = stmt.Query([]driver.Value{int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	dest := make([]driver.Value, 1)
	next := func(want error) {
		t.Helper()
		if err := rows[2].Next(dest); err != want || dest[0] != int64(2) {
			t.Errorf("Next returned %v, %v, want 2, %v", dest, err, want)
		}
	}
	rows[2].Columns()
	if err := rows[0].Close(); err != nil {
		t.Error(err)
	}
	next(nil)
	if err := rows[1].Close(); err != nil {
		t.Error(err)
	}
	next(io.EOF)
	if err := rows[2].Close(); err != nil {
		t.Error(err)
	}
	if n := countRows(t, conn); n != 1 {
		t.Errorf("%d rows were inserted, want 1", n)
	}
}

func countRows(t *testing.T, conn *SQLiteConn) int64 {
	t.Helper()
	rows, err := conn.Query("SELECT count(*) FROM t", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		t.Fatal(err)
	}
	return dest[0].(int64)
}
