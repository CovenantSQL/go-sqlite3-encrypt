//go:build cgo

package sqlite3

import (
	"database/sql/driver"
	"io"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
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

// Nor must other calls of the rows of an earlier query: they fail or return what
// the rows have read before.
func TestRowsOfEarlierQuery(t *testing.T) {
	for _, step := range []struct {
		name          string
		read, isQuery bool
	}{{"query", false, true}, {"exec", false, false}, {"query after a row", true, true}, {"exec after a row", true, false}} {
		t.Run(step.name, func(t *testing.T) {
			conn := openContextTestConn(t)
			if _, err := conn.Exec("CREATE TABLE t (a INT)", nil); err != nil {
				t.Fatal(err)
			}
			stmt, err := conn.Prepare("INSERT INTO t VALUES (?) RETURNING a")
			if err != nil {
				t.Fatal(err)
			}
			defer stmt.Close()
			dest := make([]driver.Value, 1)
			next := func(rows driver.Rows, want int64) {
				t.Helper()
				if err := rows.Next(dest); err != nil || dest[0] != want {
					t.Errorf("Next returned %v, %v, want %d", dest, err, want)
				}
			}
			earlier, err := stmt.Query([]driver.Value{int64(1)})
			if err != nil {
				t.Fatal(err)
			}
			var cols, types []string
			count := int64(1)
			if step.read {
				next(earlier, 1)
				cols, types, count = []string{"a"}, []string{"int"}, 2
				earlier.Columns()
			}
			use := func() {
				t.Helper()
				if got := earlier.Columns(); !reflect.DeepEqual(got, cols) {
					t.Errorf("columns %q, want %q", got, cols)
				}
				if got := earlier.(*SQLiteRows).DeclTypes(); !reflect.DeepEqual(got, types) {
					t.Errorf("types %q, want %q", got, types)
				}
				if err := earlier.Next(make([]driver.Value, 1)); err == nil || err == io.EOF {
					t.Errorf("Next returned %v, want an error", err)
				}
			}

			if step.isQuery {
				rows, err := stmt.Query([]driver.Value{int64(2)})
				if err != nil {
					t.Fatal(err)
				}
				use()
				rows.Columns()
				use()
				next(rows, 2)
				use()
				if err := rows.Next(dest); err != io.EOF {
					t.Errorf("Next returned %v, want EOF", err)
				}
				if err := rows.Close(); err != nil {
					t.Error(err)
				}
			} else if _, err := stmt.Exec([]driver.Value{int64(2)}); err != nil {
				t.Fatal(err)
			}
			use()
			if err := earlier.Close(); err != nil {
				t.Error(err)
			}
			if n := countRows(t, conn); n != count {
				t.Errorf("%d rows were inserted, want %d", n, count)
			}
		})
	}
}

// Rows that nobody closes must not keep their read lock after the garbage
// collector has found them.
func TestUnclosedRowsAreCollected(t *testing.T) {
	name := "file:" + filepath.Join(t.TempDir(), "test.db") + "?_busy_timeout=0"
	var conns [2]*SQLiteConn
	for i := range conns {
		conn, err := (&SQLiteDriver{}).Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conns[i] = conn.(*SQLiteConn)
	}
	if _, err := conns[0].Exec("CREATE TABLE t (a); INSERT INTO t VALUES (1), (2)", nil); err != nil {
		t.Fatal(err)
	}
	write := func() error {
		_, err := conns[1].Exec("INSERT INTO t VALUES (3)", nil)
		return err
	}
	func() {
		rows, err := conns[0].Query("SELECT a FROM t", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := rows.Next(make([]driver.Value, 1)); err != nil {
			t.Fatal(err)
		}
		if err := write(); err == nil {
			t.Fatal("open rows do not lock the database")
		}
		runtime.KeepAlive(rows)
	}()
	for deadline := time.Now().Add(contextTestTimeout); ; time.Sleep(time.Millisecond) {
		runtime.GC()
		if err := write(); err == nil {
			return
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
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
