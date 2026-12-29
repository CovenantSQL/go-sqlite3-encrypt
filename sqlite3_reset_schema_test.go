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
}

// What a full-text table has buffered in the open transaction must not get
// lost, and must not end up in the index after later rows.
func TestResetSchemaInTransaction(t *testing.T) {
	for _, module := range []string{"fts3", "fts4", "fts5"} {
		t.Run(module, func(t *testing.T) {
			conn, exec := openResetSchemaConn(t, ":memory:")
			if _, err := conn.ExecContext(context.Background(), "CREATE VIRTUAL TABLE f USING "+module+"(a)"); err != nil {
				if module == "fts5" && strings.Contains(err.Error(), "no such module") {
					t.Skip(err)
				}
				t.Fatal(err)
			}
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
	if err := conn.QueryRowContext(context.Background(), "SELECT x FROM a").Scan(&x); err == nil {
		t.Errorf("read %d from a table that was rolled back", x)
	}
}

// A full-text table that is only read after the reset must not keep what it has
// read from a transaction that is rolled back.
func TestResetSchemaReadThenRollback(t *testing.T) {
	for _, module := range []string{"fts3", "fts4", "fts5"} {
		t.Run(module, func(t *testing.T) {
			conn, exec := openResetSchemaConn(t, ":memory:")
			if _, err := conn.ExecContext(context.Background(), "CREATE VIRTUAL TABLE f USING "+module+"(a)"); err != nil {
				if module == "fts5" && strings.Contains(err.Error(), "no such module") {
					t.Skip(err)
				}
				t.Fatal(err)
			}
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
			exec("BEGIN; INSERT INTO f VALUES ('word')")
			if err := resetSchema(conn); err != nil {
				t.Fatal(err)
			}
			count(2)
			exec("ROLLBACK")
			count(1)
			exec("INSERT INTO f VALUES ('word')")
			exec("INSERT INTO f(f) VALUES ('integrity-check')")
			count(2)
		})
	}
}

// If a table cannot write what it has buffered, the schema stays.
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
