//go:build cgo && !libsqlite3 && (sqlite_trace || trace)

package sqlite3

import (
	"context"
	"errors"
	"testing"
)

// A callback must not reset the schema while a query reads a virtual table, or
// while a reset lets the virtual tables write, neither at the start of one of
// their statements nor after its end.
func TestResetSchemaInTraceCallback(t *testing.T) {
	const query = "SELECT count(*) FROM f WHERE f MATCH 'word'"
	for _, test := range []struct {
		name     string
		event    uint32
		run      func(*SQLiteConn) error
		segments int // written when run returns
	}{
		{"start of a query", TraceStmt, func(c *SQLiteConn) error { _, err := c.Exec(query, nil); return err }, 0},
		{"start of a write", TraceStmt, (*SQLiteConn).ResetSchema, 1},
		{"end of a write", TraceProfile, (*SQLiteConn).ResetSchema, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, exec := openResetSchemaFullText(t, ":memory:", "fts4")
			exec("BEGIN; INSERT INTO f VALUES ('word')")
			var inner []error
			if err := conn.Raw(func(c any) error {
				conn := c.(*SQLiteConn)
				if err := conn.SetTrace(&TraceConfig{EventMask: test.event, Callback: func(TraceInfo) int {
					inner = append(inner, conn.ResetSchema())
					return 0
				}}); err != nil {
					return err
				}
				defer conn.SetTrace(nil)
				return test.run(conn)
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
			count := func(query string, want int) {
				t.Helper()
				var n int
				if err := conn.QueryRowContext(context.Background(), query).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != want {
					t.Errorf("%s: %d, want %d", query, n, want)
				}
			}
			count("SELECT count(*) FROM f_segdir", test.segments)
			exec("COMMIT; INSERT INTO f(f) VALUES ('integrity-check')")
			count(query, 1)
		})
	}
}
