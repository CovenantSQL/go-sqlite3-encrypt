//go:build cgo && (sqlite_fts5 || fts5) && !libsqlite3

package sqlite3

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"slices"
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

// An fts5vocab table finds its FTS5 table by the ID of a cursor. This cursor must
// not take the ID of an older one that is still in use.
func TestFTS5Vocab(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a)", "CREATE VIRTUAL TABLE vf USING fts5vocab(f, 'row')",
		"CREATE VIRTUAL TABLE g USING fts5(a)", "CREATE VIRTUAL TABLE vg USING fts5vocab(g, 'row')",
		"INSERT INTO f VALUES ('one'), ('one two')", "INSERT INTO g VALUES ('three')")
	rows, err := conn.QueryContext(context.Background(), `SELECT highlight(f, 0, '[', ']') || ' ' || vf.term || vf.cnt || vg.term || vg.cnt
		FROM f CROSS JOIN vf CROSS JOIN vg WHERE f MATCH 'one'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"[one] one2three1", "[one] two1three1", "[one] two one2three1", "[one] two two1three1"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFTS5NoReadCount(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn, "CREATE VIRTUAL TABLE f USING fts5(a)")
	var n int
	if err := conn.QueryRowContext(context.Background(), "SELECT f FROM f WHERE f MATCH '*reads'").Scan(&n); err == nil || !strings.Contains(err.Error(), "unknown special query") {
		t.Errorf("got %d, error %v", n, err)
	}
}

// The values are the same with every compiler, C library and CPU.
func TestFTS5RankBits(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn, "CREATE VIRTUAL TABLE f USING fts5(a)")
	for i := 1; i <= 53; i++ {
		text := strings.Repeat("filler ", i%7)
		if i%3 == 0 {
			text += "one one "
		}
		if i%11 == 0 {
			text += "two "
		}
		if _, err := conn.ExecContext(context.Background(), "INSERT INTO f VALUES (?)", text); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := conn.QueryContext(context.Background(), "SELECT rowid, rank, bm25(f, 0.3) FROM f WHERE f MATCH 'one OR two' ORDER BY rank LIMIT 5")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := [][3]float64{
		{22, -2.948400894326457, -1.4529619661447752},
		{44, -2.593789894176754, -1.1865018131839686},
		{33, -2.379559085147385, -0.9585988910172469},
		{11, -2.090847707379067, -0.868098794962448},
		{21, -1.1596351604107422, -0.6984779222008889},
	}
	var got [][3]float64
	for rows.Next() {
		var r [3]float64
		if err := rows.Scan(&r[0], &r[1], &r[2]); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%v\nwant\n%v", got, want)
	}
}

// Wrong text in a 'delete' command makes the index count more rows with a word
// than rows.
func TestFTS5RankMoreHitsThanRows(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a, content='')",
		"INSERT INTO f(rowid, a) VALUES (1, 'one'), (2, 'one'), (3, 'one')",
		"INSERT INTO f(f, rowid, a) VALUES ('delete', 1, 'x'), ('delete', 2, 'x')")
	var rank sql.NullFloat64
	if err := conn.QueryRowContext(context.Background(), "SELECT rank FROM f WHERE f MATCH 'one' AND rowid = 3").Scan(&rank); err != nil {
		t.Fatal(err)
	}
	if !rank.Valid || rank.Float64 != -1e-6 {
		t.Errorf("got %v, want -1e-06", rank)
	}
}

func TestFTS5LocaleSameOnEveryConnection(t *testing.T) {
	ctx := context.Background()
	var value [2][]byte
	var conn *sql.Conn
	for i := range value {
		conn = openFTS5(t, ":memory:")
		if err := conn.QueryRowContext(ctx, "SELECT fts5_locale('en_US', 'one')").Scan(&value[i]); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(value[0], value[1]) {
		t.Errorf("got %x and %x", value[0], value[1])
	}

	// A value from another connection is a text with a locale too.
	execFTS5(t, conn, "CREATE VIRTUAL TABLE f USING fts5(a, locale=1)")
	if _, err := conn.ExecContext(ctx, "INSERT INTO f VALUES (?)", value[0]); err != nil {
		t.Fatal(err)
	}
	var text, locale string
	if err := conn.QueryRowContext(ctx, "SELECT a, fts5_get_locale(f, 0) FROM f WHERE f MATCH 'one'").Scan(&text, &locale); err != nil {
		t.Fatal(err)
	}
	if text != "one" || locale != "en_US" {
		t.Errorf("got %q with locale %q", text, locale)
	}
}

// What a table stores must depend on the committed writes only. Between them,
// one of two connections runs a transaction that is rolled back, or closes.
func TestFTS5SameIndex(t *testing.T) {
	for _, test := range []struct {
		name, options, before, rolledBack, after string
	}{
		{"rank", "", "", "INSERT INTO f(f, rank) VALUES ('rank', 'bm25(10.0)')", "INSERT INTO r SELECT rank FROM f WHERE f MATCH 'one'"},
		{"secure-delete", "", "", "INSERT INTO f(f, rank) VALUES ('secure-delete', 1)", "DELETE FROM f WHERE rowid = 2"},
		{"name in capitals", "", "INSERT INTO f(f, rank) VALUES ('rank', 'bm25(1.0)'), ('RANK', 'bm25(10.0)')", "", "INSERT INTO r SELECT rank FROM f WHERE f MATCH 'one'"},
		{"both names stored", "", "INSERT INTO f(f, rank) VALUES ('rank', 'bm25(1.0)'); INSERT INTO f_config VALUES ('RANK', 'bm25(2.0)'); INSERT INTO f(f, rank) VALUES ('RANK', 'bm25(10.0)')", "", "INSERT INTO r SELECT rank FROM f WHERE f MATCH 'one'"},
		// The index begins with a counter of the changes of the settings.
		{"rebuild after open", "", "INSERT INTO f(f, rank) VALUES ('automerge', 8)", "", "INSERT INTO f(f) VALUES ('rebuild')"},
		{"delete-all after rollback", ", content=''", "", "INSERT INTO f(f, rank) VALUES ('automerge', 8)", "INSERT INTO f(f) VALUES ('delete-all')"},
		{"row without a token", ", content='', contentless_delete=1", "INSERT INTO f VALUES ('')", "", "INSERT INTO f VALUES ('one')"},
	} {
		var stored [2]string
		for i := range stored {
			name := filepath.Join(t.TempDir(), "test.db")
			conn := openFTS5(t, name)
			execFTS5(t, conn,
				"CREATE VIRTUAL TABLE f USING fts5(a"+test.options+")",
				"CREATE TABLE r (a)",
				"INSERT INTO f VALUES ('one'), ('one two'), ('two three')",
				test.before)
			if i == 1 {
				if test.rolledBack != "" {
					execFTS5(t, conn, "BEGIN", test.rolledBack, "ROLLBACK")
				} else {
					conn.Close()
					conn = openFTS5(t, name)
				}
			}
			execFTS5(t, conn, test.after)
			stored[i] = storedFTS5(t, conn)
		}
		if stored[0] != stored[1] {
			t.Errorf("%s: stored\n%s\nand\n%s", test.name, stored[0], stored[1])
		}
	}
}

// A transaction can go on and be committed after a statement in it has failed.
func TestFTS5SameIndexAfterFailure(t *testing.T) {
	for _, test := range []struct {
		name, options, before, failed, after string
	}{
		{"deletemerge", ", content='', contentless_delete=1",
			"INSERT INTO f(f, rank) VALUES ('deletemerge', 50)",
			"INSERT INTO f(f, rank) VALUES ('deletemerge', 'x')",
			"DELETE FROM f WHERE rowid = 1; INSERT INTO f(f, rank) VALUES ('merge', 1)"},
		// The statement leaves the rowid that it has picked in f_docsize.
		{"origin", ", content='', contentless_delete=1, locale=1", "",
			"INSERT INTO f VALUES (substr(fts5_locale('en_US', 'x'), 1, 18))",
			"INSERT INTO r SELECT quote(origin) FROM f_docsize"},
		{"rebuild", ", content='c'",
			`CREATE TABLE c (a);
			INSERT INTO c VALUES ('one'), ('one two'), ('two three');
			INSERT INTO f(f, rank) VALUES ('secure-delete', 1);
			DELETE FROM f WHERE rowid = 1;
			INSERT INTO c VALUES (substr(fts5_locale('en_US', 'x'), 1, 18))`,
			"INSERT INTO f(f) VALUES ('rebuild')",
			"DELETE FROM f WHERE rowid = 2"},
	} {
		// The connection stays open, is new when the statement fails, or is new after it.
		var stored [3]string
		for i := range stored {
			name := filepath.Join(t.TempDir(), "test.db")
			conn := openFTS5(t, name)
			execFTS5(t, conn,
				"CREATE VIRTUAL TABLE f USING fts5(a"+test.options+")",
				"CREATE TABLE r (a)",
				"INSERT INTO f VALUES ('one'), ('one two'), ('two three')",
				test.before)
			if i == 1 {
				conn = openFTS5(t, name)
			}
			execFTS5(t, conn, "BEGIN")
			if _, err := conn.ExecContext(context.Background(), test.failed); err == nil {
				t.Errorf("%s: %s: no error", test.name, test.failed)
			}
			execFTS5(t, conn, "COMMIT")
			if i == 2 {
				conn = openFTS5(t, name)
			}
			execFTS5(t, conn, test.after)
			stored[i] = storedFTS5(t, conn)
		}
		if stored[1] != stored[0] || stored[2] != stored[0] {
			t.Errorf("%s: stored\n%s", test.name, strings.Join(stored[:], "\n"))
		}
	}
}

// The name of a setting must not depend on functions of the application.
func TestFTS5SettingName(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	if err := conn.Raw(func(c any) error {
		return c.(*SQLiteConn).RegisterFunc("lower", func(string) string { return "other" }, true)
	}); err != nil {
		t.Fatal(err)
	}
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a)",
		"INSERT INTO f(f, rank) VALUES ('HASHSIZE', 100)")
	var names string
	if err := conn.QueryRowContext(context.Background(), "SELECT group_concat(k) FROM (SELECT k FROM f_config ORDER BY k)").Scan(&names); err != nil {
		t.Fatal(err)
	}
	if want := "hashsize,version"; names != want {
		t.Errorf("got %s, want %s", names, want)
	}
}

func storedFTS5(t *testing.T, conn *sql.Conn) (stored string) {
	t.Helper()
	if err := conn.QueryRowContext(context.Background(), `SELECT group_concat(v, '|') FROM (
		SELECT a AS v FROM r
		UNION ALL SELECT k || ' ' || v FROM f_config
		UNION ALL SELECT id || ' ' || hex(block) FROM f_data
		UNION ALL SELECT segid || ' ' || hex(term) || ' ' || pgno FROM f_idx)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestFTS5OpenQueryKeepsRank(t *testing.T) {
	ctx := context.Background()
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a)",
		"INSERT INTO f VALUES ('one'), ('one')",
		"INSERT INTO f(f, rank) VALUES ('rank', 'bm25(2.0)')")
	var want float64
	if err := conn.QueryRowContext(ctx, "SELECT rank FROM f WHERE f MATCH 'one'").Scan(&want); err != nil {
		t.Fatal(err)
	}
	// The first row does not need the rank function, the second one does.
	rows, err := conn.QueryContext(ctx, "SELECT CASE rowid WHEN 1 THEN 0 ELSE rank END FROM f WHERE f MATCH 'one'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	execFTS5(t, conn, "INSERT INTO f(f, rank) VALUES ('rank', 'bm25(3.0)')")
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	var got float64
	if err := rows.Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

// failFTS5Load makes the n-th query of the settings of f fail.
func failFTS5Load(t *testing.T, conn *sql.Conn, n int) {
	t.Helper()
	if err := conn.Raw(func(c any) error {
		c.(*SQLiteConn).RegisterAuthorizer(func(op int, table, column, db string) int {
			if op == SQLITE_READ && table == "f_config" && column == "k" {
				if n--; n == 0 {
					return SQLITE_DENY
				}
			}
			return SQLITE_OK
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFTS5SettingsAfterError(t *testing.T) {
	ctx := context.Background()
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a)",
		"INSERT INTO f VALUES ('one')",
		"INSERT INTO f(f, rank) VALUES ('rank', 'bm25(2.0)')")
	const query = "SELECT rank FROM f WHERE f MATCH 'one'"
	var want, got float64
	if err := conn.QueryRowContext(ctx, query).Scan(&want); err != nil {
		t.Fatal(err)
	}
	execFTS5(t, conn, "BEGIN", "INSERT INTO f VALUES ('one')", "ROLLBACK")
	failFTS5Load(t, conn, 1)
	if err := conn.QueryRowContext(ctx, query).Scan(&got); err == nil {
		t.Fatal("the settings were not loaded")
	}
	if err := conn.QueryRowContext(ctx, query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestFTS5WrongVersion(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a)",
		"INSERT INTO f VALUES ('one')",
		"UPDATE f_config SET v = 9 WHERE k = 'version'",
		"BEGIN", "INSERT INTO f VALUES ('two')", "ROLLBACK") // makes FTS5 load the settings again
	for i := 0; i < 2; i++ {
		var n int
		err := conn.QueryRowContext(context.Background(), "SELECT count(*) FROM f WHERE f MATCH 'one'").Scan(&n)
		if err == nil || !strings.HasSuffix(err.Error(), "expected 4 or 5)") {
			t.Errorf("query %d: got %d rows, error %v", i, n, err)
		}
	}
}

func TestFTS5SettingsOfOtherConnection(t *testing.T) {
	var stored [2]string
	for i := range stored {
		name := filepath.Join(t.TempDir(), "test.db")
		conn := openFTS5(t, name)
		execFTS5(t, conn,
			"CREATE VIRTUAL TABLE f USING fts5(a)",
			"CREATE TABLE r (a)",
			"INSERT INTO f VALUES ('one')")
		execFTS5(t, openFTS5(t, name), "INSERT INTO f(f, rank) VALUES ('hashsize', 1)")
		if i == 1 {
			conn = openFTS5(t, name)
		}
		execFTS5(t, conn, "INSERT INTO f VALUES ('two'), ('three'), ('four')")
		stored[i] = storedFTS5(t, conn)
	}
	if stored[0] != stored[1] {
		t.Errorf("stored\n%s\nand\n%s", stored[0], stored[1])
	}
}

// The command also sets the version of the index back, which a connection that
// was open before must see.
func TestFTS5RebuildOnOtherConnection(t *testing.T) {
	var stored [2]string
	for i := range stored {
		name := filepath.Join(t.TempDir(), "test.db")
		conn := openFTS5(t, name)
		execFTS5(t, conn,
			"CREATE VIRTUAL TABLE f USING fts5(a)",
			"CREATE TABLE r (a)",
			"INSERT INTO f VALUES ('one'), ('one two'), ('two three')",
			"INSERT INTO f(f, rank) VALUES ('secure-delete', 1)",
			"DELETE FROM f WHERE rowid = 1")
		execFTS5(t, openFTS5(t, name), "INSERT INTO f(f) VALUES ('rebuild')")
		if i == 1 {
			conn = openFTS5(t, name)
		}
		execFTS5(t, conn, "DELETE FROM f WHERE rowid = 2")
		stored[i] = storedFTS5(t, conn)
	}
	if stored[0] != stored[1] {
		t.Errorf("stored\n%s\nand\n%s", stored[0], stored[1])
	}
}

// The transaction can go on, so the command must fail before it deletes the index.
func TestFTS5RebuildAfterError(t *testing.T) {
	name := filepath.Join(t.TempDir(), "test.db")
	conn := openFTS5(t, name)
	execFTS5(t, conn,
		"CREATE VIRTUAL TABLE f USING fts5(a)",
		"CREATE TABLE r (a)",
		"INSERT INTO f VALUES ('one')",
		"INSERT INTO f(f, rank) VALUES ('automerge', 8)")
	want := storedFTS5(t, conn)
	conn = openFTS5(t, name)
	execFTS5(t, conn, "SELECT a FROM f WHERE 0", "BEGIN") // opens the table
	failFTS5Load(t, conn, 2)                              // the first one is at the start of a write
	if _, err := conn.ExecContext(context.Background(), "INSERT INTO f(f) VALUES ('rebuild')"); err == nil {
		t.Error("no error")
	}
	execFTS5(t, conn, "COMMIT")
	if got := storedFTS5(t, conn); got != want {
		t.Errorf("stored\n%s\nwant\n%s", got, want)
	}
}

func TestFTS5RebuildCorruptIndex(t *testing.T) {
	name := filepath.Join(t.TempDir(), "test.db")
	execFTS5(t, openFTS5(t, name),
		"CREATE VIRTUAL TABLE f USING fts5(a)",
		"INSERT INTO f VALUES ('one')",
		"DELETE FROM f_data")
	conn := openFTS5(t, name)
	const query = "SELECT count(*) FROM f WHERE f MATCH 'one'"
	var n int
	if err := conn.QueryRowContext(context.Background(), query).Scan(&n); err == nil {
		t.Errorf("got %d rows from a corrupt index", n)
	}
	execFTS5(t, conn, "INSERT INTO f(f) VALUES ('rebuild')")
	if err := conn.QueryRowContext(context.Background(), query).Scan(&n); err != nil || n != 1 {
		t.Errorf("got %d rows, error %v", n, err)
	}
}

// With secure-delete, FTS5 removes the entries of a deleted row from the index
// instead of adding delete flags. That must not change what a search finds.
func TestFTS5SecureDelete(t *testing.T) {
	const (
		rows  = "WITH RECURSIVE i(x) AS (VALUES (1) UNION ALL SELECT x + 1 FROM i WHERE x < 400) INSERT INTO f(rowid, a) SELECT x, "
		text  = "'one two three four five six seven'"
		on    = "INSERT INTO f(f, rank) VALUES ('secure-delete', 1)"
		count = "SELECT count(*) FROM f WHERE f MATCH "
	)
	for _, c := range []struct {
		name, options, query string
		want                 int
		writes               []string
	}{
		{"detail=none", ", detail=none", count + "'one'", 1, []string{
			"INSERT INTO f(rowid, a) VALUES (1, 'one'), (2, 'one')",
			"REPLACE INTO f(rowid, a) VALUES (1, 'one'), (2, 'one')",
			on, "DELETE FROM f WHERE rowid = 1"}},
		{"page with the next word", "", count + "'a AND b'", 0, []string{
			rows + "iif(x <= 200, 'a', 'b') FROM i",
			on, "DELETE FROM f WHERE rowid BETWEEN 100 AND 200"}},
		{"doclist-index of a deleted word", "", count + "'c AND a'", 4, []string{
			rows + "iif(x % 100 = 0, 'a c', iif(x < 300, 'b c', 'c')) FROM i",
			on, "DELETE FROM f WHERE a = 'b c'"}},
		{"long position list", "", "SELECT count(*) FROM f_data WHERE instr(block, '0one')", 1, []string{
			"INSERT INTO f(rowid, a) VALUES (1, 'one')",
			on, "UPDATE f SET a = replace(printf('%.150c', 'x'), 'x', 'one ')"}},
		{"older entry after a merge", "", count + "'one AND seven'", 399, []string{
			rows + text + " FROM i", "INSERT INTO f(rowid, a) VALUES (401, 'one')", "INSERT INTO f(f) VALUES ('optimize')",
			"DELETE FROM f WHERE rowid = 1", "INSERT INTO f(rowid, a) VALUES (1, " + text + ")",
			"INSERT INTO f(f, rank) VALUES ('merge', 100)",
			on, "DELETE FROM f WHERE rowid = 1"}},
		{"older entry after a part of a merge", "", count + "'one AND seven'", 399, []string{
			rows + text + " FROM i", "INSERT INTO f(rowid, a) VALUES (401, 'one')", "INSERT INTO f(f) VALUES ('optimize')",
			"DELETE FROM f WHERE rowid = 1", "INSERT INTO f(rowid, a) VALUES (1, " + text + ")",
			"INSERT INTO f(f, rank) VALUES ('merge', 1)",
			on, "DELETE FROM f WHERE rowid = 1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := openFTS5(t, ":memory:")
			execFTS5(t, conn,
				"CREATE VIRTUAL TABLE f USING fts5(a"+c.options+")",
				"INSERT INTO f(f, rank) VALUES ('pgsz', 32)",
				"INSERT INTO f(f, rank) VALUES ('usermerge', 2)")
			execFTS5(t, conn, c.writes...)
			var got int
			if err := conn.QueryRowContext(context.Background(), c.query).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("%s: got %d, want %d", c.query, got, c.want)
			}
			if _, err := conn.ExecContext(context.Background(), "INSERT INTO f(f) VALUES ('integrity-check')"); err != nil {
				t.Error(err)
			}
		})
	}
}

const createContentlessUnindexed = "CREATE VIRTUAL TABLE g USING fts5(a, b UNINDEXED, content='', contentless_unindexed=1)"

func TestFTS5ContentlessUnindexedDrop(t *testing.T) {
	conn := openFTS5(t, ":memory:")
	execFTS5(t, conn, createContentlessUnindexed, "DROP TABLE g", createContentlessUnindexed)
}

func TestFTS5ContentlessUnindexedRename(t *testing.T) {
	ctx := context.Background()
	conn := openFTS5(t, ":memory:")
	check := func(query, want string) {
		t.Helper()
		var got string
		if err := conn.QueryRowContext(ctx, query).Scan(&got); err != nil || got != want {
			t.Errorf("%s: got %q, error %v, want %q", query, got, err, want)
		}
	}
	execFTS5(t, conn, createContentlessUnindexed, "INSERT INTO g(rowid, a, b) VALUES (1, 'one', 'two')",
		"CREATE TABLE h_content (id INTEGER PRIMARY KEY, c1)", "INSERT INTO h_content VALUES (1, 'other')")
	if _, err := conn.ExecContext(ctx, "ALTER TABLE g RENAME TO h"); err == nil {
		t.Error("the new name of the _content table is in use: no error")
	}
	check("SELECT b FROM g WHERE g MATCH 'one'", "two")
	check("SELECT c1 FROM h_content", "other")

	execFTS5(t, conn, "ALTER TABLE g RENAME TO k")
	check("SELECT b FROM k WHERE k MATCH 'one'", "two")
}

// Without an unindexed column there is no _content table, so somebody else can
// have a table with that name.
func TestFTS5ContentlessNoUnindexedColumn(t *testing.T) {
	execFTS5(t, openFTS5(t, ":memory:"), "CREATE TABLE h_content (x)",
		"CREATE VIRTUAL TABLE g USING fts5(a, content='', contentless_unindexed=1)",
		"ALTER TABLE g RENAME TO h", "DROP TABLE h", "SELECT x FROM h_content")
}
