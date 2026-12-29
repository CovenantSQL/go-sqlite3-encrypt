//go:build cgo

package sqlite3

import (
	"database/sql"
	"database/sql/driver"
	"io"
	"os"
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
			if err := stmt.Close(); err != nil {
				t.Error(err)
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
	conns := openTwoTestConns(t)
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

// Exec must end a statement that returns rows, or it is not committed and the
// connection keeps the write lock.
func TestExecReturning(t *testing.T) {
	conns := openTwoTestConns(t)
	conn, other := conns[0], conns[1]
	if _, err := conn.Exec("CREATE TABLE p (a PRIMARY KEY); CREATE TABLE t (a REFERENCES p DEFERRABLE INITIALLY DEFERRED)", nil); err != nil {
		t.Fatal(err)
	}
	stmt, err := conn.Prepare("INSERT INTO t VALUES (?), (?) RETURNING a")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	want := int64(0)
	for _, exec := range []struct {
		name string
		run  func(a driver.Value) (driver.Result, error)
	}{
		{"prepared", func(a driver.Value) (driver.Result, error) { return stmt.Exec([]driver.Value{a, a}) }},
		{"arguments", func(a driver.Value) (driver.Result, error) {
			return conn.Exec("INSERT INTO t VALUES (?), (?) RETURNING a", []driver.Value{a, a})
		}},
		{"no arguments", func(a driver.Value) (driver.Result, error) {
			value := "NULL"
			if a != nil {
				value = "1"
			}
			return conn.Exec("INSERT INTO t VALUES ("+value+"), ("+value+") RETURNING a", nil)
		}},
	} {
		// No row of p has the value 1, which only the commit finds out.
		if _, err := exec.run(int64(1)); err == nil || err.Error() != "FOREIGN KEY constraint failed" {
			t.Errorf("%s: %v, want a constraint error", exec.name, err)
		}
		res, err := exec.run(nil)
		if err != nil {
			t.Fatalf("%s: %v", exec.name, err)
		}
		if n, _ := res.RowsAffected(); n != 2 {
			t.Errorf("%s: %d rows affected, want 2", exec.name, n)
		}
		if _, err := other.Exec("INSERT INTO t VALUES (NULL)", nil); err != nil {
			t.Errorf("%s: another connection cannot write: %v", exec.name, err)
		}
		want += 3
		if n := countRows(t, other); n != want {
			t.Errorf("%s: another connection reads %d rows, want %d", exec.name, n, want)
		}
	}
}

// A prepared query must not keep its read lock after Exec.
func TestExecOfQueryReleasesLock(t *testing.T) {
	conns := openTwoTestConns(t)
	if _, err := conns[0].Exec("CREATE TABLE t (a); INSERT INTO t VALUES (1), (2)", nil); err != nil {
		t.Fatal(err)
	}
	stmt, err := conns[0].Prepare("SELECT a FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	if _, err := stmt.Exec(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := conns[1].Exec("UPDATE t SET a = 3", nil); err != nil {
		t.Errorf("another connection writes: %v", err)
	}
}

// Exec must run a write that returns rows to its end, but not a read.
func TestExecRunsWritesToTheEnd(t *testing.T) {
	name := filepath.Join(t.TempDir(), "test.db")
	c, err := (&SQLiteDriver{}).Open("file:" + name + "?_auto_vacuum=incremental&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	conn := c.(*SQLiteConn)
	exec := func(query string) {
		t.Helper()
		if _, err := conn.Exec(query, nil); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	size := func() int64 {
		t.Helper()
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	exec("PRAGMA wal_autocheckpoint = 1; CREATE TABLE t (a); INSERT INTO t VALUES (zeroblob(100000))")
	exec("DELETE FROM t")
	full := size()
	exec("PRAGMA incremental_vacuum")
	exec("PRAGMA wal_checkpoint")
	empty := size()
	if empty > full/2 {
		t.Errorf("incremental_vacuum: %d bytes became %d", full, empty)
	}
	exec("INSERT INTO t VALUES (zeroblob(100000)) RETURNING rowid")
	if n := size(); n < empty+full/2 {
		t.Errorf("no checkpoint after a write that returns a row: %d bytes became %d", empty, n)
	}
	exec("SELECT abs(column1) FROM (VALUES (1), (-9223372036854775808))") // the second row is an error
}

// Scan closes the rows before the statement has ended, and that commits it. The
// error of the commit must not get lost, also if the statement is cached.
func TestQueryRowReturnsErrorOfCommit(t *testing.T) {
	const insert = "INSERT INTO t VALUES (?) RETURNING a"
	for _, name := range []string{":memory:?_foreign_keys=1", ":memory:?_foreign_keys=1&_stmt_cache_size=8"} {
		db, err := sql.Open("sqlite3", name)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		if _, err := db.Exec("CREATE TABLE p (a PRIMARY KEY); CREATE TABLE t (a REFERENCES p DEFERRABLE INITIALLY DEFERRED)"); err != nil {
			t.Fatal(err)
		}
		var a sql.NullInt64
		// No row of p has the value 1.
		if err := db.QueryRow(insert, 1).Scan(&a); err == nil || err.Error() != "FOREIGN KEY constraint failed" {
			t.Errorf("%s: %v, want a constraint error", name, err)
		}
		if err := db.QueryRow(insert, nil).Scan(&a); err != nil {
			t.Errorf("%s: after the error: %v", name, err)
		}
		var n int
		if err := db.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil || n != 1 {
			t.Errorf("%s: %d rows, %v, want 1", name, n, err)
		}
	}
}

// A statement of a transaction is closed at once, even with open rows. They must
// not look as if they had been read to their end.
func TestRowsOfClosedStatement(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("VALUES (1), (2)")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := stmt.Query()
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if rows.Next() || rows.Err() == nil {
		t.Error("no error for the second row")
	}
}

func openTwoTestConns(t *testing.T) (conns [2]*SQLiteConn) {
	t.Helper()
	name := "file:" + filepath.Join(t.TempDir(), "test.db") + "?_busy_timeout=0&_foreign_keys=1"
	for i := range conns {
		conn, err := (&SQLiteDriver{}).Open(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conns[i] = conn.(*SQLiteConn)
	}
	return conns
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
