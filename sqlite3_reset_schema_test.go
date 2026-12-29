//go:build cgo && !libsqlite3

package sqlite3

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// insertResetSchemaWords inserts a row into the full-text table f that needs
// many new pages once the table writes what it has buffered.
const insertResetSchemaWords = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000) " +
	"INSERT INTO f SELECT group_concat('w' || i, ' ') FROM n"

func openResetSchemaConn(t *testing.T, name string) (*sql.Conn, func(string)) {
	t.Helper()
	db, err := sql.Open("sqlite3", name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, func(query string) {
		t.Helper()
		if _, err := conn.ExecContext(context.Background(), query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
}

// openResetSchemaFullText opens a connection and creates the full-text table f.
func openResetSchemaFullText(t *testing.T, name, module string) (*sql.Conn, func(string)) {
	t.Helper()
	conn, exec := openResetSchemaConn(t, name)
	if _, err := conn.ExecContext(context.Background(), "CREATE VIRTUAL TABLE f USING "+module+"(a)"); err != nil {
		if module == "fts5" && strings.Contains(err.Error(), "no such module") {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	return conn, exec
}

func resetSchema(conn *sql.Conn) error {
	return conn.Raw(func(c any) error {
		return c.(*SQLiteConn).ResetSchema()
	})
}

// resetSchemaColumns returns the columns of the full-text table f, which it has
// read from the schema when conn first used it.
func resetSchemaColumns(t *testing.T, conn *sql.Conn) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), "SELECT * FROM f")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	return cols
}

func TestResetSchema(t *testing.T) {
	conn, exec := openResetSchemaConn(t, ":memory:")
	exec("CREATE TABLE c (a); CREATE VIRTUAL TABLE f USING fts4(content=c)")
	exec("DROP TABLE c; CREATE TABLE c (a, b)")
	// Open rows still need the schema.
	rows, err := conn.QueryContext(context.Background(), "SELECT 1 UNION ALL SELECT 2")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	var sqliteErr Error
	if err := resetSchema(conn); !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrBusy ||
		!strings.Contains(err.Error(), "statements in progress") {
		t.Fatalf("reset with open rows: %v, want an error", err)
	}
	if !rows.Next() {
		t.Fatalf("no second row after the refused reset: %v", rows.Err())
	}
	rows.Close()
	if cols := resetSchemaColumns(t, conn); !reflect.DeepEqual(cols, []string{"a"}) {
		t.Fatalf("columns after the refused reset: %v, want [a]", cols)
	}

	if err := resetSchema(conn); err != nil {
		t.Fatal(err)
	}
	if cols := resetSchemaColumns(t, conn); !reflect.DeepEqual(cols, []string{"a", "b"}) {
		t.Errorf("columns after the reset: %v, want [a b]", cols)
	}

	exec("BEGIN; DROP TABLE c; CREATE TABLE c (a, b, d)")
	if err := resetSchema(conn); err != nil {
		t.Fatal(err)
	}
	if cols := resetSchemaColumns(t, conn); !reflect.DeepEqual(cols, []string{"a", "b", "d"}) {
		t.Errorf("columns after the reset in a transaction: %v, want [a b d]", cols)
	}
}

// What a full-text table has buffered in the open transaction must not get
// lost, and must not end up in the index after later rows.
func TestResetSchemaInTransaction(t *testing.T) {
	for _, module := range []string{"fts3", "fts4", "fts5"} {
		t.Run(module, func(t *testing.T) {
			conn, exec := openResetSchemaFullText(t, ":memory:", module)
			insert, err := conn.PrepareContext(context.Background(), "INSERT INTO f VALUES (?)")
			if err != nil {
				t.Fatal(err)
			}
			defer insert.Close()
			exec("BEGIN")
			for _, word := range []string{"one", "two", "three"} {
				if _, err := insert.Exec(word + " same"); err != nil {
					t.Fatal(err)
				}
				if err := resetSchema(conn); err != nil {
					t.Fatal(err)
				}
			}
			exec("UPDATE f SET a = 'four same' WHERE a = 'two same'")
			exec("COMMIT")
			exec("INSERT INTO f(f) VALUES ('integrity-check')")
			var rowids string
			if err := conn.QueryRowContext(context.Background(),
				"SELECT group_concat(rowid) FROM (SELECT rowid FROM f WHERE f MATCH 'same' ORDER BY rowid)").Scan(&rowids); err != nil {
				t.Fatal(err)
			}
			if rowids != "1,2,3" {
				t.Errorf("found the rows %s, want 1,2,3", rowids)
			}
		})
	}
}

// An R-Tree table that was written in the open transaction keeps a blob open,
// which SQLite counts as a running statement.
func TestResetSchemaInTransactionRTree(t *testing.T) {
	conn, exec := openResetSchemaConn(t, ":memory:")
	exec("CREATE VIRTUAL TABLE r USING rtree(id, x0, x1)")
	exec("BEGIN")
	for i := 0; i < 3; i++ {
		exec("INSERT INTO r(x0, x1) VALUES (0, 1)")
		if err := resetSchema(conn); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := conn.QueryContext(context.Background(), "INSERT INTO r(x0, x1) VALUES (0, 1), (0, 1) RETURNING id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	if err := resetSchema(conn); err == nil {
		t.Error("no error while a statement that writes is running")
	}
	rows.Close()
	exec("COMMIT")

	var count int
	var check string
	if err := conn.QueryRowContext(context.Background(), "SELECT count(*), rtreecheck('r') FROM r WHERE x1 >= 1").Scan(&count, &check); err != nil {
		t.Fatal(err)
	}
	if count != 5 || check != "ok" {
		t.Errorf("%d rows, %s, want 5 rows, ok", count, check)
	}
}

// A rollback after the reset must still make the connection forget the tables
// of the transaction, before another connection creates others in their place.
func TestResetSchemaThenRollback(t *testing.T) {
	name := "file:" + filepath.Join(t.TempDir(), "test.db")
	conn, exec := openResetSchemaConn(t, name)
	_, execOther := openResetSchemaConn(t, name)
	exec("BEGIN; CREATE TABLE a (x)")
	if err := resetSchema(conn); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO a VALUES (1)")
	exec("ROLLBACK")
	execOther("CREATE TABLE b (y); INSERT INTO b VALUES (2)")
	var x int
	if err := conn.QueryRowContext(context.Background(), "SELECT x FROM a").Scan(&x); err == nil || !strings.Contains(err.Error(), "no such table") {
		t.Errorf("read %d, %v from a table that was rolled back, want no such table", x, err)
	}
}

// A full-text table that is only read after the reset must not keep what it has
// read from a transaction or savepoint that is rolled back.
func TestResetSchemaReadThenRollback(t *testing.T) {
	for _, module := range []string{"fts3", "fts4", "fts5"} {
		for _, rollback := range []string{"ROLLBACK", "ROLLBACK TO s; COMMIT"} {
			t.Run(module+" "+rollback, func(t *testing.T) {
				conn, exec := openResetSchemaFullText(t, ":memory:", module)
				count := func(want int) {
					t.Helper()
					var n int
					if err := conn.QueryRowContext(context.Background(), "SELECT count(*) FROM f WHERE f MATCH 'word'").Scan(&n); err != nil {
						t.Fatal(err)
					}
					if n != want {
						t.Errorf("found %d rows, want %d", n, want)
					}
				}
				exec("INSERT INTO f VALUES ('word')")
				exec("BEGIN; SAVEPOINT s; INSERT INTO f VALUES ('word')")
				if err := resetSchema(conn); err != nil {
					t.Fatal(err)
				}
				count(2)
				exec(rollback)
				count(1)
				exec("INSERT INTO f VALUES ('word')")
				exec("INSERT INTO f(f) VALUES ('integrity-check')")
				count(2)
			})
		}
	}
}

// An error can roll the transaction back. The virtual tables must then forget
// what they have buffered in it, or they write it in the next transaction. Only
// open rows that read from a table keep the read lock.
func TestResetSchemaFailsAndRollsBack(t *testing.T) {
	const read = "SELECT a FROM t"
	for _, module := range []string{"fts3", "fts4", "fts5"} {
		for _, query := range []string{"", "SELECT 1 UNION ALL SELECT 2", read} {
			t.Run(module+" "+query, func(t *testing.T) {
				name := "file:" + filepath.Join(t.TempDir(), "test.db") + "?_busy_timeout=0"
				conn, exec := openResetSchemaFullText(t, name, module)
				other, execOther := openResetSchemaConn(t, name)
				exec("CREATE VIRTUAL TABLE r USING rtree(id, x0, x1); CREATE TABLE t (a); INSERT INTO t VALUES (1), (2)")
				exec("BEGIN; SAVEPOINT s; " + insertResetSchemaWords)
				exec("INSERT INTO r VALUES (1, 0, 1)") // has a blob open when f fails
				var rows *sql.Rows
				if query != "" {
					var err error
					if rows, err = conn.QueryContext(context.Background(), query); err != nil {
						t.Fatal(err)
					}
					defer rows.Close()
					if !rows.Next() {
						t.Fatal(rows.Err())
					}
				}
				exec("PRAGMA max_page_count = 1") // no more pages than now
				var sqliteErr Error
				if err := resetSchema(conn); !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrFull {
					t.Fatalf("reset without space: %v, want %v", err, ErrFull)
				}
				if _, err := other.ExecContext(context.Background(), "UPDATE t SET a = a"); (err != nil) != (query == read) {
					t.Errorf("another connection writes: %v", err)
				}
				if rows != nil {
					if !rows.Next() {
						t.Errorf("no second row after the reset: %v", rows.Err())
					}
					rows.Close()
				}
				execOther("UPDATE t SET a = a")
				exec("PRAGMA max_page_count = 100000") // would also release the lock

				exec("INSERT INTO f VALUES ('w1 last')")
				exec("INSERT INTO f(f) VALUES ('integrity-check')")
				exec("BEGIN; INSERT INTO r VALUES (1, 2, 3); COMMIT")
				var n, x0 int
				var check string
				if err := conn.QueryRowContext(context.Background(), "SELECT (SELECT count(*) FROM f WHERE f MATCH 'w1'), "+
					"(SELECT sum(x0) FROM r), rtreecheck('r')").Scan(&n, &x0, &check); err != nil {
					t.Fatal(err)
				}
				if n != 1 || x0 != 2 || check != "ok" {
					t.Errorf("found %d rows, x0 %d, %s, want 1 row, 2, ok", n, x0, check)
				}
			})
		}
	}
}

// SQLite uses the schema while it prepares a statement, so a callback must not
// reset it.
func TestResetSchemaInAuthorizer(t *testing.T) {
	conn, exec := openResetSchemaConn(t, ":memory:")
	exec("CREATE TABLE t (a)")
	var inner []error
	if err := conn.Raw(func(c any) error {
		conn := c.(*SQLiteConn)
		conn.RegisterAuthorizer(func(int, string, string, string) int {
			inner = append(inner, conn.ResetSchema())
			return SQLITE_OK
		})
		defer conn.RegisterAuthorizer(nil)
		_, err := conn.Exec("DROP TABLE t", nil)
		return err
	}); err != nil {
		t.Error(err)
	}
	if len(inner) == 0 {
		t.Error("no call of the callback")
	}
	for _, err := range inner {
		var sqliteErr Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrBusy {
			t.Errorf("reset in the callback: %v, want %v", err, ErrBusy)
		}
	}
}

// A refused reset lets the virtual tables write what they have buffered. An open
// query that has started to read it must still find all rows.
func TestResetSchemaDuringFullTextQuery(t *testing.T) {
	for _, module := range []string{"fts3", "fts4", "fts5"} {
		t.Run(module, func(t *testing.T) {
			conn, exec := openResetSchemaFullText(t, ":memory:", module)
			exec("BEGIN; INSERT INTO f VALUES ('word'), ('word'), ('word')")
			rows, err := conn.QueryContext(context.Background(), "SELECT rowid FROM f WHERE f MATCH 'word'")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			n := 0
			for rows.Next() {
				n++
				var sqliteErr Error
				if err := resetSchema(conn); !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrBusy {
					t.Errorf("reset during a query: %v, want %v", err, ErrBusy)
				}
			}
			if err := rows.Err(); err != nil || n != 3 {
				t.Errorf("read %d rows, %v, want 3", n, err)
			}
			exec("COMMIT; INSERT INTO f(f) VALUES ('integrity-check')")
		})
	}
}

// While a statement writes, the virtual tables must not write what they have
// buffered: an error would roll back what the statement has done.
func TestResetSchemaDuringWrite(t *testing.T) {
	for _, module := range []string{"fts3", "fts4", "fts5"} {
		t.Run(module, func(t *testing.T) {
			conn, exec := openResetSchemaFullText(t, ":memory:", module)
			rows, err := conn.QueryContext(context.Background(), insertResetSchemaWords+" RETURNING rowid")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			if !rows.Next() {
				t.Fatal(rows.Err())
			}
			exec("PRAGMA max_page_count = 1") // no more pages than now
			var sqliteErr Error
			if err := resetSchema(conn); !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrBusy {
				t.Errorf("reset during a write: %v, want %v", err, ErrBusy)
			}
			exec("PRAGMA max_page_count = 100000")
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := conn.QueryRowContext(context.Background(), "SELECT count(*) FROM f WHERE f MATCH 'w1'").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Errorf("found %d rows, want 1", n)
			}
			exec("INSERT INTO f(f) VALUES ('integrity-check')")
		})
	}
}

// If a table cannot write what it has buffered, and the transaction is still
// open, the schema stays.
func TestResetSchemaFails(t *testing.T) {
	conn, exec := openResetSchemaConn(t, ":memory:")
	exec("CREATE TABLE c (a); CREATE VIRTUAL TABLE f USING fts4(content=c)")
	exec("DROP TABLE c; CREATE TABLE c (a, b)")
	exec("BEGIN; DROP TABLE f_segments; INSERT INTO f(docid, a) VALUES (1, 'word')")
	if err := resetSchema(conn); err == nil {
		t.Error("no error from a table that cannot write")
	}
	if cols := resetSchemaColumns(t, conn); !reflect.DeepEqual(cols, []string{"a"}) {
		t.Errorf("columns after the failed reset: %v, want [a]", cols)
	}
	// The table still has what it has buffered, and COMMIT cannot write it either.
	if _, err := conn.ExecContext(context.Background(), "COMMIT"); err == nil || strings.Contains(err.Error(), "no transaction") {
		t.Errorf("COMMIT returned %v, want the error of the table", err)
	}
	exec("INSERT INTO f(docid, a) VALUES (2, 'other')")
	var ids string
	if err := conn.QueryRowContext(context.Background(), "SELECT group_concat(docid) FROM f WHERE f MATCH 'word OR other'").Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if ids != "2" {
		t.Errorf("found the rows %s after the failed COMMIT, want 2", ids)
	}
}

// A reset must not leave behind what the virtual tables of the transaction hold.
func TestResetSchemaMemory(t *testing.T) {
	const child = "TEST_RESET_SCHEMA_MEMORY"
	if os.Getenv(child) == "" {
		// The limit is for the whole process, and SQL cannot remove it again.
		cmd := exec.Command(os.Args[0], "-test.run=^TestResetSchemaMemory$")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	conn, run := openResetSchemaConn(t, ":memory:")
	run("PRAGMA hard_heap_limit = 5000000")
	run("CREATE VIRTUAL TABLE f USING fts4(a)")
	run("BEGIN")
	for i := 0; i < 1000; i++ {
		run("INSERT INTO f VALUES ('word')")
		if err := resetSchema(conn); err != nil {
			t.Fatalf("reset %d: %v", i, err)
		}
	}
}

func TestResetSchemaClosed(t *testing.T) {
	c, err := (&SQLiteDriver{}).Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.(*SQLiteConn).ResetSchema(); err == nil {
		t.Error("no error from a closed connection")
	}
}
