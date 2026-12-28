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
// While a statement is running or has open rows, it returns an error and
// changes nothing. In a transaction, the virtual tables first write what they
// have buffered, as at a savepoint. If they cannot, it returns their error and
// does not forget the schema. Prepared statements can still be used.
func (c *SQLiteConn) ResetSchema() error {
	if c.db == nil {
		return errConnClosed
	}
	if rv := C._sqlite3_reset_schema(c.db); rv != C.SQLITE_OK {
		return c.lastError()
	}
	return nil
}
