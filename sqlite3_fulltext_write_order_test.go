//go:build cgo && !libsqlite3

package sqlite3

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// With a savepoint after each request, the database must not depend on whether
// the requests share a transaction. ResetSchema in a transaction must do as well.
func TestFullTextWriteOrder(t *testing.T) {
	ctx := context.Background()
	open := func() *sql.Conn {
		t.Helper()
		db, err := sql.Open("sqlite3", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	var text strings.Builder
	for word := 0; word < 3000; word++ {
		fmt.Fprintf(&text, "w%d ", word*104729%50021)
	}
	file := func(a, b, end string) (data []byte) {
		conn := open()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := conn.ExecContext(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec("CREATE VIRTUAL TABLE a USING " + a + "(c)")
		exec("CREATE VIRTUAL TABLE b USING " + b + "(c)")
		exec("BEGIN")
		for _, tables := range [][]string{{"a"}, {"b", "a"}, {"a", "b"}} {
			for _, table := range tables {
				exec("INSERT INTO "+table+" VALUES (?)", text.String())
			}
			if end == "reset" {
				if err := resetSchema(conn); err != nil {
					t.Fatal(err)
				}
				continue
			}
			exec("SAVEPOINT s; RELEASE s" + end)
		}
		exec("COMMIT")
		if err := conn.Raw(func(c any) (err error) {
			data, err = c.(*SQLiteConn).Serialize("")
			return
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	modules := []string{"fts3", "fts4"}
	var fts5 bool
	if err := open().QueryRowContext(ctx, "SELECT sqlite_compileoption_used('ENABLE_FTS5')").Scan(&fts5); err != nil {
		t.Fatal(err)
	}
	if fts5 {
		modules = append(modules, "fts5")
	}
	for _, a := range modules {
		for _, b := range modules {
			want := file(a, b, "")
			if !bytes.Equal(file(a, b, "; COMMIT; BEGIN"), want) {
				t.Errorf("%s and %s: the database depends on the transactions", a, b)
			}
			if !bytes.Equal(file(a, b, "reset"), want) {
				t.Errorf("%s and %s: a reset of the schema is not like a savepoint", a, b)
			}
		}
	}
}
