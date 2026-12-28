//go:build cgo && !libsqlite3

package sqlite3

/*
#include "sqlite3-binding.h"

// Defined in sqlite3-binding.c, not a function of SQLite.
void _sqlite3_reset_changes(sqlite3*);
*/
import "C"

// ResetChanges sets the results of last_insert_rowid() and changes() to 0, as
// on a new connection. The result of total_changes() is not reset.
//
// Work that earlier statements left open can set the values again. Call it when
// no statement is running or has open rows. After writes to a full-text table
// in the open transaction, set a savepoint first, so that the table writes its
// buffered terms before the reset.
//
// It does nothing once the connection has been closed.
func (c *SQLiteConn) ResetChanges() {
	if c.db == nil {
		return
	}
	C._sqlite3_reset_changes(c.db)
}
