//go:build cgo && !libsqlite3

package sqlite3

/*
#include "sqlite3-binding.h"

// Defined in sqlite3-binding.c, not a function of SQLite.
int _sqlite3_reset_schema(sqlite3*);
*/
import "C"

// ResetSchema makes the connection forget the schema, so that the next
// statement reads it again and connects to the virtual tables again, as on a
// new connection. Without that, a virtual table can keep what it has read when
// the connection first used it, for example the columns of the content table
// of an FTS4 table that has been replaced since.
//
// In a transaction, the virtual tables first write what they have buffered, as
// at a savepoint. That can change last_insert_rowid() and changes(), so call
// ResetChanges after ResetSchema, not before. If a table cannot write, or if a
// statement is running, ResetSchema returns an error and the connection keeps
// the schema. A query runs from its first step until its rows end or are closed.
//
// Do not use ResetSchema with cache=shared: such connections share one schema.
func (c *SQLiteConn) ResetSchema() error {
	if c.db == nil {
		return errConnClosed
	}
	if rv := C._sqlite3_reset_schema(c.db); rv != C.SQLITE_OK {
		return c.lastError()
	}
	return nil
}
