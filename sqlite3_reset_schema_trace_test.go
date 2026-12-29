//go:build cgo && !libsqlite3 && (sqlite_trace || trace)

package sqlite3

import (
	"context"
	"errors"
	"testing"
)

// A callback must not reset the schema while a reset lets the virtual tables
// write, neither at the start of one of their statements nor after its end.
func TestResetSchemaInTraceCallback(t *testing.T) {
	for _, event := range []uint32{TraceStmt, TraceProfile} {
		conn, exec := openResetSchemaFullText(t, ":memory:", "fts4")
		exec("BEGIN; INSERT INTO f VALUES ('word')")
		var inner []error
		if err := conn.Raw(func(c any) error {
			conn := c.(*SQLiteConn)
			if err := conn.SetTrace(&TraceConfig{EventMask: event, Callback: func(TraceInfo) int {
				inner = append(inner, conn.ResetSchema())
				return 0
			}}); err != nil {
				return err
			}
			defer conn.SetTrace(nil)
			return conn.ResetSchema()
		}); err != nil {
			t.Errorf("event %d: %v", event, err)
		}
		if len(inner) == 0 {
			t.Errorf("event %d: no call of the callback", event)
		}
		for _, err := range inner {
			var sqliteErr Error
			if !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrBusy {
				t.Errorf("event %d: reset in the callback: %v, want %v", event, err, ErrBusy)
			}
		}
		exec("COMMIT; INSERT INTO f(f) VALUES ('integrity-check')")
		var n int
		if err := conn.QueryRowContext(context.Background(), "SELECT count(*) FROM f WHERE f MATCH 'word'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("event %d: found %d rows, want 1", event, n)
		}
	}
}
