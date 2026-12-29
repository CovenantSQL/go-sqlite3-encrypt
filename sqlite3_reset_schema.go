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
// In a transaction, the virtual tables first write what they have buffered and
// leave the transaction, as at a commit. That can change changes(), so call
// ResetChanges after ResetSchema, not before. SQLite calls the xSync and xCommit
// methods of their modules for this, although the transaction can still be
// rolled back. So a module of a loaded extension must not make changes permanent
// there.
//
// ResetSchema returns an error if a statement is running, and the connection
// then keeps the schema. A query runs from its first step until its rows end or
// are closed. It also returns an error if a virtual table cannot write. Some of
// these errors, such as ErrFull, roll the transaction back. After the others the
// connection keeps the schema and the transaction is still open, but the table
// can have written a part, so roll it back.
//
// After a reset, SQLite takes the schema as changed until the transaction ends.
// So each ROLLBACK TO makes the connection forget it again, and rows that are
// open at a ROLLBACK or ROLLBACK TO end with ErrAbortRollback.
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
