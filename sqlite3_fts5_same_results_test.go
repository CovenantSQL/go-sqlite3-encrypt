//go:build cgo && (sqlite_fts5 || fts5) && !libsqlite3

package sqlite3

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func openFTS5(t *testing.T, name string) *sql.Conn {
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
	return conn
}

func execFTS5(t *testing.T, conn *sql.Conn, queries ...string) {
	t.Helper()
	for _, q := range queries {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// The hidden column with the name of the table is the ID of the cursor, which
// auxiliary functions use to find it.
func TestFTS5CursorID(t *testing.T) {
	ctx := context.Background()
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a)",
		"INSERT INTO f VALUES ('one'), ('one two'), ('two three'), ('three one')")

	for i := 0; i < 3; i++ {
		var id int
		if err := conn.QueryRowContext(ctx, "SELECT f FROM f").Scan(&id); err != nil {
			t.Fatal(err)
		}
		if id != 1 {
			t.Errorf("query %d: got cursor ID %d, want 1", i, id)
		}
	}

	var x, y int
	var hx, hy string
	if err := conn.QueryRowContext(ctx, `SELECT x.f, y.f, highlight(x.f, 0, '[', ']'), highlight(y.f, 0, '[', ']')
		FROM f x, f y WHERE x.f MATCH 'one AND two' AND y.f MATCH 'two AND three'`).Scan(&x, &y, &hx, &hy); err != nil {
		t.Fatal(err)
	}
	if x == y || hx != "[one] [two]" || hy != "[two] [three]" {
		t.Errorf("two cursors in a query: got %d %q and %d %q", x, hx, y, hy)
	}

	// Open a cursor after an older one was closed and a newer one was not.
	open := func(word string) *sql.Rows {
		t.Helper()
		rows, err := conn.QueryContext(ctx, "SELECT f, highlight(f, 0, '[', ']') FROM f WHERE f MATCH ?", word)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { rows.Close() })
		return rows
	}
	next := func(rows *sql.Rows, want string) (id int) {
		t.Helper()
		var got string
		if !rows.Next() {
			t.Fatalf("no row, want %q: %v", want, rows.Err())
		}
		if err := rows.Scan(&id, &got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		return id
	}
	one := open("one")
	next(one, "[one]")
	two := open("two")
	idTwo := next(two, "one [two]")
	one.Close()
	three := open("three")
	if id := next(three, "two [three]"); id == idTwo {
		t.Errorf("two open cursors have the ID %d", id)
	}
	next(two, "[two] three")
	next(three, "[three] one")
}

func TestFTS5NoReadCount(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn, "CREATE VIRTUAL TABLE f USING fts5(a)")
	var n int
	if err := conn.QueryRowContext(context.Background(), "SELECT f FROM f WHERE f MATCH '*reads'").Scan(&n); err == nil || !strings.Contains(err.Error(), "unknown special query") {
		t.Errorf("got %d, error %v", n, err)
	}
}
