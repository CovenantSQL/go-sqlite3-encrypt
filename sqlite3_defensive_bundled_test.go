//go:build cgo && !libsqlite3

package sqlite3

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefensiveIndex(t *testing.T) {
	for _, module := range defensiveModules() {
		column := map[string]string{
			"fts3": "f_segdir(root)", "fts4": "f_stat(value)", "fts5": "f_config(v)", "rtree": "f_node(data)",
		}[module]
		for _, q := range []string{"CREATE INDEX i ON " + column, "CREATE UNIQUE INDEX i ON " + column} {
			_, err := openDefensive(t, module, "1")[0].ExecContext(context.Background(), q)
			if err == nil || !strings.Contains(err.Error(), "may not be indexed") {
				t.Errorf("%s: got error %v", q, err)
			}
			if _, err := openDefensive(t, module, "0")[0].ExecContext(context.Background(), q); err != nil {
				t.Errorf("not defensive: %s: %v", q, err)
			}
		}
	}
}

// A connection that still knows a table as a shadow table reads the schema again.
func TestDefensiveAfterChange(t *testing.T) {
	for _, q := range []string{
		"INSERT INTO f_segdir (root) VALUES (1)",
		"CREATE INDEX i ON f_segdir (root)",
		"CREATE TRIGGER t AFTER INSERT ON f_segdir BEGIN SELECT 1; END",
		"CREATE TRIGGER t AFTER INSERT ON s BEGIN INSERT INTO f_segdir VALUES (1); END",
		"CREATE TABLE f_stat (a)",
		"ALTER TABLE f_segdir RENAME TO g",
		"DROP TABLE f_segdir",
		"INSERT INTO r VALUES (1)", // fires a trigger from before the virtual table
	} {
		conns := openDefensive(t, "rtree", "1")
		for i, queries := range [][]string{
			{"DROP TABLE f", "CREATE TABLE s (a)", "CREATE TABLE r (a)", "CREATE TRIGGER u AFTER INSERT ON r BEGIN DELETE FROM f_segdir; END", "CREATE VIRTUAL TABLE f USING fts3(a)"},
			{"DROP TABLE f", "CREATE TABLE f_segdir (root)"},
			{q},
		} {
			for _, q := range queries {
				if _, err := conns[i%2].ExecContext(context.Background(), q); err != nil {
					t.Errorf("%s: %v", q, err)
				}
			}
		}
	}
}

// The name of a shadow table that does not exist yet is reserved, also when the
// connection has to read the schema again.
func TestDefensiveNames(t *testing.T) {
	ctx := context.Background()
	for _, q := range []string{
		"CREATE TABLE f_stat (id INTEGER PRIMARY KEY, value BLOB)",
		"CREATE VIEW f_stat AS SELECT 1",
		"CREATE VIRTUAL TABLE f_stat USING fts3(a)",
	} {
		for name, before := range map[string][2][]string{
			"loaded schema":                {},
			"rollback":                     {{"BEGIN", "CREATE TABLE s (a)", "ROLLBACK"}},
			"change of another connection": {nil, {"CREATE TABLE s (a)"}},
		} {
			conns := openDefensive(t, "fts3", "1")
			for i, queries := range before {
				for _, q := range queries {
					if _, err := conns[i].ExecContext(ctx, q); err != nil {
						t.Fatalf("%s: %v", q, err)
					}
				}
			}
			if _, err := conns[0].ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), "reserved") {
				t.Errorf("%s, %s: got error %v", q, name, err)
			}
		}
	}
}

// A table with the name of the virtual table in another database changes nothing.
func TestDefensiveOtherDatabase(t *testing.T) {
	ctx := context.Background()
	open := func(file string, queries ...string) *sql.Conn {
		t.Helper()
		db, err := sql.Open("sqlite3", file+"?_defensive=1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		for _, q := range queries {
			if _, err := conn.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		return conn
	}

	file := filepath.Join(t.TempDir(), "test.db")
	conn := open(file, "CREATE TEMP TABLE f (x)", "CREATE VIRTUAL TABLE main.f USING fts3(a)", "CREATE TABLE s (a)")
	for q, want := range map[string]string{
		"INSERT INTO f_content VALUES (1, 'one')":                                                         "may not be modified",
		"CREATE TRIGGER main.t AFTER INSERT ON f_content BEGIN SELECT 1; END":                             "cannot create triggers on shadow tables",
		"CREATE TEMP TRIGGER t AFTER INSERT ON main.s BEGIN INSERT INTO f_content VALUES (1, 'one'); END": "may not write to shadow table",
		"CREATE TABLE main.f_stat (id, value)":                                                            "reserved",
	} {
		if _, err := conn.ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got error %v, want %q", q, err, want)
		}
	}
	open(file, "INSERT INTO f VALUES ('one')")

	// The table of main is not a shadow table of the virtual table in temp.
	open(filepath.Join(t.TempDir(), "test.db"),
		"CREATE VIRTUAL TABLE temp.f USING fts3(a)", "CREATE TABLE main.f_stat (a)", "INSERT INTO main.f_stat VALUES (1)")
}

// A virtual table cannot get a name that makes something else its shadow table,
// also if its module would not use that shadow table.
func TestDefensiveNamesInUse(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct{ args, name string }{
		{"rtree(id, x1, x2)", "g_node"},
		{"fts3(a)", "g_docsize"},
		{"fts3(a)", "g_stat"},
		{"fts4(a)", "g_stat"},
		{"fts4(a, matchinfo=fts3)", "g_docsize"},
		{"fts4(content='', a)", "g_content"},
		{"fts5(a, columnsize=0)", "g_docsize"},
		{"fts5(a, content='')", "g_content"},
	} {
		if strings.HasPrefix(test.args, "fts5") && !compileOptionUsed("ENABLE_FTS5") {
			continue
		}
		for kind, columns := range map[string]string{"TABLE": " (x)", "VIEW": " AS SELECT 1"} {
			conns := openDefensive(t, "rtree", "1")
			exec := func(i int, q string) {
				t.Helper()
				if _, err := conns[i].ExecContext(ctx, q); err != nil {
					t.Errorf("%s, %s %s, connection %d: %s: %v", test.args, kind, test.name, i, q, err)
				}
			}
			exec(0, "CREATE VIRTUAL TABLE e USING "+test.args)
			exec(0, "CREATE "+kind+" "+test.name+columns)
			for i, conn := range conns {
				for _, q := range []string{"CREATE VIRTUAL TABLE g USING " + test.args, "ALTER TABLE e RENAME TO g"} {
					if _, err := conn.ExecContext(ctx, q); err == nil || err.Error() != "name of a shadow table of g is in use" {
						t.Errorf("%s, %s %s, connection %d: %s: got error %v", test.args, kind, test.name, i, q, err)
					}
				}
			}
			// The other connection has to notice that the name is free.
			exec(0, "DROP "+kind+" "+test.name)
			exec(1, "ALTER TABLE e RENAME TO g")
			exec(0, "CREATE VIRTUAL TABLE e USING "+test.args)
		}
	}
}

// An FTS3 table makes its _stat table when it merges. A table that is renamed is
// not in the way of its new name.
func TestDefensiveStat(t *testing.T) {
	conn := openDefensive(t, "rtree", "1")[0]
	for _, q := range []string{
		"CREATE VIRTUAL TABLE g_stat USING fts3(a)",
		"ALTER TABLE g_stat RENAME TO g",
		"INSERT INTO g VALUES ('one')",
		"INSERT INTO g(g) VALUES ('merge=4,2')",
		"SELECT * FROM g_stat",
	} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// A contentless FTS5 table with unindexed columns has a _content table, which
// must follow it when it is renamed or dropped.
func TestDefensiveContentlessUnindexed(t *testing.T) {
	if !compileOptionUsed("ENABLE_FTS5") {
		t.Skip("no FTS5")
	}
	ctx := context.Background()
	conn := openDefensive(t, "rtree", "1")[0]
	create := "CREATE VIRTUAL TABLE g USING fts5(a, b UNINDEXED, content='', contentless_unindexed=1)"
	for _, q := range []string{
		// Without an unindexed column, there is no _content table.
		"CREATE VIRTUAL TABLE g USING fts5(a, content='', contentless_unindexed=1)",
		"ALTER TABLE g RENAME TO h", "DROP TABLE h",
		create, "DROP TABLE g",
		create, "INSERT INTO g(rowid, a, b) VALUES (1, 'one', 'two')", "ALTER TABLE g RENAME TO h",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var got string
	if err := conn.QueryRowContext(ctx, "SELECT b FROM h WHERE h MATCH 'one'").Scan(&got); err != nil || got != "two" {
		t.Errorf("got %q, error %v, want two", got, err)
	}
	if _, err := conn.ExecContext(ctx, "DROP TABLE h"); err != nil {
		t.Error(err)
	}
	var left int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name GLOB '[gh]*'").Scan(&left); err != nil || left != 0 {
		t.Errorf("%d tables left, error %v", left, err)
	}

	// Without the mode, somebody else can have a table with that name.
	conn = openDefensive(t, "rtree", "0")[0]
	for _, q := range []string{
		"CREATE TABLE g_content (x)",
		"CREATE VIRTUAL TABLE g USING fts5(a, content='', contentless_unindexed=1)",
		"DROP TABLE g",
		"SELECT * FROM g_content",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Errorf("not defensive: %s: %v", q, err)
		}
	}
}

// Copies of a database have the shadow tables too, and their tables work.
func TestDefensiveCopies(t *testing.T) {
	ctx := context.Background()
	for _, module := range defensiveModules() {
		src := openDefensive(t, module, "1")[0]
		for _, how := range []string{"sqlcipher_export", "backup"} {
			path := filepath.Join(t.TempDir(), "copy.db")
			if how == "sqlcipher_export" {
				for _, q := range []string{"ATTACH '" + path + "' AS e KEY ''", "SELECT sqlcipher_export('e')", "DETACH e"} {
					if _, err := src.ExecContext(ctx, q); err != nil {
						t.Fatalf("%s: %s: %v", module, q, err)
					}
				}
			}
			db, err := sql.Open("sqlite3", path+"?_defensive=1")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			if how == "backup" {
				dst, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				err = dst.Raw(func(dst any) error {
					return src.Raw(func(src any) error {
						backup, err := dst.(*SQLiteConn).Backup("main", src.(*SQLiteConn), "main")
						if err != nil {
							return err
						}
						if _, err := backup.Step(-1); err != nil {
							backup.Finish()
							return err
						}
						return backup.Finish()
					})
				})
				if err != nil {
					t.Fatalf("%s: backup: %v", module, err)
				}
				dst.Close()
			}
			insert, count := "INSERT INTO f VALUES ('one')", "SELECT count(*) FROM f WHERE f MATCH 'one'"
			if module == "rtree" {
				insert, count = "INSERT INTO f VALUES (2, 2, 3)", "SELECT count(*) FROM f WHERE x2 > 2"
			}
			if _, err := db.Exec(insert); err != nil {
				t.Errorf("%s, %s: %v", module, how, err)
			}
			var n int
			if err := db.QueryRow(count).Scan(&n); err != nil || n != 2 {
				t.Errorf("%s, %s: %d rows, error %v, want 2 rows", module, how, n, err)
			}
		}
	}
}
