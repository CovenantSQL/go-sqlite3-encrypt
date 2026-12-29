//go:build cgo

package sqlite3

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// The columns of a query and their types must be those of its rows, also if
// another connection has changed the schema since this one has read it.
func TestColumnsAfterSchemaChange(t *testing.T) {
	const query = "SELECT * FROM t"
	for _, prepared := range []bool{false, true} {
		name := "file:" + filepath.Join(t.TempDir(), "test.db")
		open := func() *sql.DB {
			t.Helper()
			db, err := sql.Open("sqlite3", name)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			db.SetMaxOpenConns(1)
			return db
		}
		db, other := open(), open()
		if _, err := other.Exec("CREATE TABLE t (a); INSERT INTO t VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		run := func() (*sql.Rows, error) { return db.Query(query) }
		if prepared {
			stmt, err := db.Prepare(query)
			if err != nil {
				t.Fatal(err)
			}
			defer stmt.Close()
			run = func() (*sql.Rows, error) { return stmt.Query() }
		}

		for _, step := range []struct {
			change string
			cols   []string
			types  []string
			row    []any
		}{
			{"SELECT 'no change'", []string{"a"}, []string{""}, []any{int64(1)}},
			{"ALTER TABLE t ADD COLUMN b INT DEFAULT 2", []string{"a", "b"}, []string{"", "INT"}, []any{int64(1), int64(2)}},
			{"ALTER TABLE t RENAME COLUMN b TO c", []string{"a", "c"}, []string{"", "INT"}, []any{int64(1), int64(2)}},
			{"ALTER TABLE t DROP COLUMN a", []string{"c"}, []string{"INT"}, []any{int64(2)}},
			{"DROP TABLE t; CREATE TABLE t (d DATETIME); INSERT INTO t VALUES (3)",
				[]string{"d"}, []string{"DATETIME"}, []any{time.Unix(3, 0).UTC()}},
		} {
			if _, err := other.Exec(step.change); err != nil {
				t.Fatal(err)
			}
			rows, err := run()
			if err != nil {
				t.Fatal(err)
			}
			cols, err := rows.Columns()
			if err != nil {
				t.Fatal(err)
			}
			columnTypes, err := rows.ColumnTypes()
			if err != nil {
				t.Fatal(err)
			}
			var types []string
			for _, c := range columnTypes {
				types = append(types, c.DatabaseTypeName())
			}
			if !rows.Next() {
				t.Fatalf("%s: no row: %v", step.change, rows.Err())
			}
			row := make([]any, len(cols))
			dest := make([]any, len(cols))
			for i := range row {
				dest[i] = &row[i]
			}
			if err := rows.Scan(dest...); err != nil {
				t.Fatal(err)
			}
			rows.Close()
			if !reflect.DeepEqual(cols, step.cols) || !reflect.DeepEqual(types, step.types) || !reflect.DeepEqual(row, step.row) {
				t.Errorf("prepared %t, %s: columns %v %q, row %v, want %v %q, %v",
					prepared, step.change, cols, types, row, step.cols, step.types, step.row)
			}
		}
	}
}

// The types of single columns must be those of the rows too, whether or not
// Columns has been called before.
func TestColumnTypeAfterSchemaChange(t *testing.T) {
	conns := openTwoTestConns(t)
	conn, other := conns[0], conns[1]
	exec := func(query string) {
		t.Helper()
		if _, err := other.Exec(query, nil); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE t (a TEXT); INSERT INTO t VALUES (NULL)")
	stmt, err := conn.Prepare("SELECT * FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	query := func() *SQLiteRows {
		t.Helper()
		rows, err := stmt.Query(nil)
		if err != nil {
			t.Fatal(err)
		}
		return rows.(*SQLiteRows)
	}
	check := func(rows *SQLiteRows, name string, scan reflect.Type) {
		t.Helper()
		if got := rows.ColumnTypeScanType(0); got != scan {
			t.Errorf("scan type %v, want %v", got, scan)
		}
		if got := rows.ColumnTypeDatabaseTypeName(0); got != name {
			t.Errorf("type %q, want %q", got, name)
		}
	}
	integer, unknown := scanType("INTEGER"), scanType("")

	exec("DROP TABLE t; CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1)")
	first := query()
	check(first, "INTEGER", integer)
	second := query()
	check(first, "", unknown)
	check(second, "INTEGER", integer)
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	check(second, "", unknown)

	exec("DROP TABLE t; CREATE TABLE t (a DATETIME); INSERT INTO t VALUES (1)")
	third := query()
	defer third.Close()
	if got := third.ColumnTypeDatabaseTypeName(0); got != "DATETIME" {
		t.Errorf("type %q, want DATETIME", got)
	}
}

// A caller of the driver can pass the values of an earlier query to Next, which
// are too many if another connection has dropped a column.
func TestNextWithTooManyValues(t *testing.T) {
	conns := openTwoTestConns(t)
	if _, err := conns[1].Exec("CREATE TABLE t (a, b); INSERT INTO t VALUES (1, 2), (3, 4)", nil); err != nil {
		t.Fatal(err)
	}
	stmt, err := conns[0].Prepare("SELECT * FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	if _, err := conns[1].Exec("ALTER TABLE t DROP COLUMN b", nil); err != nil {
		t.Fatal(err)
	}
	rows, err := stmt.Query(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	dest := make([]driver.Value, 2)
	if err := rows.Next(dest); err == nil || err.Error() != "sqlite3: 2 values for a row of 1 columns" {
		t.Errorf("Next returned %v, want an error", err)
	}
	if err := rows.Next(dest[:1]); err != nil || dest[0] != int64(3) {
		t.Errorf("Next returned %v, %v, want the second row", dest[:1], err)
	}
}

// Query must not run a statement: only Next and the methods for columns do.
func TestColumnsTakesFirstStep(t *testing.T) {
	for _, name := range []string{":memory:", ":memory:?_stmt_cache_size=8"} {
		t.Run(name, func(t *testing.T) { testColumnsTakesFirstStep(t, name) })
	}
}

func testColumnsTakesFirstStep(t *testing.T, name string) {
	c, err := (&SQLiteDriver{}).Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	conn := c.(*SQLiteConn)
	if _, err := conn.Exec("CREATE TABLE t (a INTEGER PRIMARY KEY)", nil); err != nil {
		t.Fatal(err)
	}
	const insert = "INSERT INTO t VALUES (1) RETURNING a"
	dest := make([]driver.Value, 1)
	for _, step := range []struct {
		name, query string
		columns     bool
		err         string
		count       int64
	}{
		{"closed before the first step", insert, false, "", 0},
		{"not the last statement", insert + "; SELECT 1", true, "", 0},
		{"after Columns", insert, true, "", 1},
		{"after an error in Columns", insert, true, "UNIQUE constraint failed: t.a", 1},
	} {
		rows, err := conn.Query(step.query, nil)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if step.columns {
			if cols := rows.Columns(); len(cols) != 1 {
				t.Errorf("%s: columns %v", step.name, cols)
			}
			err = rows.Next(dest)
			if step.err == "" && (err != nil || dest[0] != int64(1)) || step.err != "" && (err == nil || err.Error() != step.err) {
				t.Errorf("%s: Next returned %v, %v", step.name, dest, err)
			}
		}
		if err := rows.Close(); err != nil {
			t.Errorf("%s: %v", step.name, err)
		}
		if count := countRows(t, conn); count != step.count {
			t.Errorf("%s: %d rows, want %d", step.name, count, step.count)
		}
	}
}

// Close must return an error of the step that Columns takes if Next has not.
func TestErrorOfColumns(t *testing.T) {
	const insert = "INSERT OR FAIL INTO t VALUES (1), (1) RETURNING a"
	for _, step := range []struct {
		name           string
		prepared, next bool
		before         func(driver.Stmt) error
	}{
		{"Close", false, false, nil}, {"Close, prepared", true, false, nil},
		{"Next", false, true, nil}, {"Next, prepared", true, true, nil},
		{"Next, closed", true, true, driver.Stmt.Close},
		{"Next, run again", true, true, func(stmt driver.Stmt) error {
			_, err := stmt.Query(nil)
			return err
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			conn := openContextTestConn(t)
			if _, err := conn.Exec("CREATE TABLE t (a UNIQUE)", nil); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var stmt driver.Stmt
			var rows driver.Rows
			var err error
			if step.prepared {
				if stmt, err = conn.Prepare(insert); err != nil {
					t.Fatal(err)
				}
				defer stmt.Close()
				rows, err = stmt.(*SQLiteStmt).QueryContext(ctx, nil)
			} else {
				rows, err = conn.QueryContext(ctx, insert, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			rows.Columns()
			cancel()
			if step.before != nil {
				if err := step.before(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if step.next {
				err = rows.Next(make([]driver.Value, 1))
			} else {
				err = rows.Close()
			}
			if err == nil || err.Error() != "UNIQUE constraint failed: t.a" {
				t.Errorf("got %v, want a constraint error", err)
			}
			if err := rows.Close(); err != nil {
				t.Errorf("Close returned %v again", err)
			}
			if n := countRows(t, conn); n != 1 {
				t.Errorf("%d rows, want 1", n)
			}
		})
	}
}

func TestColumnsContextCancelDuringStep(t *testing.T) {
	conn := openContextTestConn(t)
	started, stopQuery := registerContextTestQuery(t, conn)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, err := conn.QueryContext(ctx, contextTestControlledQuery, contextTestQueryArgs(contextTestMaxRows))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	done := make(chan error, 1)
	go func() {
		rows.Columns()
		done <- rows.Next(make([]driver.Value, 1))
	}()
	select {
	case <-started:
	case <-time.After(contextTestTimeout):
		t.Fatal("query did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Next error = %v, want context.Canceled", err)
		}
	case <-time.After(contextTestTimeout):
		_ = stopContextTestQuery(t, stopQuery, done)
		t.Fatal("Columns did not return after cancellation")
	}
}

// Rows whose context is canceled already do not run, so they must not interrupt
// other rows of the connection.
func TestColumnsContextCanceledBeforeStep(t *testing.T) {
	conn := openContextTestConn(t)
	other, err := conn.Query("WITH RECURSIVE c (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c) SELECT n FROM c", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dest := make([]driver.Value, 1)
	for i := int64(1); i <= 2000; i++ {
		rows, err := conn.QueryContext(ctx, "SELECT 1 AS a", nil)
		if err != nil {
			t.Fatal(err)
		}
		if cols := rows.Columns(); !reflect.DeepEqual(cols, []string{"a"}) {
			t.Fatalf("columns %q, want [a]", cols)
		}
		if err := other.Next(dest); err != nil || dest[0] != i {
			t.Fatalf("Next of the other rows returned %v, %v, want %d", dest, err, i)
		}
		if err := rows.Next(dest); !errors.Is(err, context.Canceled) {
			t.Fatalf("Next returned %v, want context.Canceled", err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestColumnsPanicClearsActiveRows(t *testing.T) {
	conn := openContextTestConn(t)
	if err := conn.RegisterFunc("columns_panic", func() int64 { panic("test") }, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, err := conn.QueryContext(ctx, "SELECT columns_panic()", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Columns did not panic")
			}
		}()
		rows.Columns()
	}()
	conn.mu.Lock()
	defer conn.mu.Unlock()
	if conn.activeRows != nil {
		t.Error("active rows are still set")
	}
}
