//go:build cgo

package sqlite3

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// openDefensive returns two connections to a database with a table f that
// uses the module.
func openDefensive(t *testing.T, module, defensive string) [2]*sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "test.db")+"?_defensive="+defensive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var conns [2]*sql.Conn
	for i := range conns {
		if conns[i], err = db.Conn(context.Background()); err != nil {
			t.Fatal(err)
		}
		conn := conns[i]
		t.Cleanup(func() { conn.Close() })
	}
	columns, row := "a", "'one'"
	if module == "rtree" {
		columns, row = "id, x1, x2", "1, 2, 3"
	}
	for _, q := range []string{
		"CREATE VIRTUAL TABLE f USING " + module + "(" + columns + ")",
		"INSERT INTO f VALUES (" + row + ")",
	} {
		if _, err := conns[0].ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return conns
}

func defensiveModules() []string {
	modules := []string{"fts3", "fts4", "rtree"}
	if compileOptionUsed("ENABLE_FTS5") {
		modules = append(modules, "fts5")
	}
	return modules
}

func TestDefensiveShadowTables(t *testing.T) {
	if _, n, _ := Version(); n < 3044000 {
		t.Skip("the mode covers less before SQLite 3.44.0")
	}
	ctx := context.Background()
	for _, module := range defensiveModules() {
		table := map[string]string{"fts3": "f_segdir", "fts4": "f_stat", "fts5": "f_config", "rtree": "f_node"}[module]
		for _, q := range []string{
			"INSERT INTO " + table + " SELECT * FROM " + table + " WHERE 0",
			"DELETE FROM " + table,
			"CREATE TRIGGER g AFTER INSERT ON " + table + " BEGIN SELECT 1; END",
			"ALTER TABLE " + table + " ADD COLUMN z",
			"DROP TABLE " + table,
		} {
			for i, conn := range openDefensive(t, module, "1") {
				if _, err := conn.ExecContext(ctx, q); err == nil {
					t.Errorf("%s, connection %d: %s: no error", module, i, q)
				}
			}
			if _, err := openDefensive(t, module, "0")[0].ExecContext(ctx, q); err != nil {
				t.Errorf("%s, not defensive: %s: %v", module, q, err)
			}
		}
	}
}

// A trigger from before the virtual table cannot write to its shadow tables,
// and nothing else can take the name of a shadow table that does not exist yet.
func TestDefensiveTrigger(t *testing.T) {
	ctx := context.Background()
	for _, module := range defensiveModules() {
		table := map[string]string{"fts3": "g_segdir", "fts4": "g_stat", "fts5": "g_config", "rtree": "g_node"}[module]
		columns := map[string]string{"rtree": "id, x1, x2"}[module]
		if columns == "" {
			columns = "a"
		}
		conn := openDefensive(t, module, "1")[0]
		for _, q := range []string{
			"CREATE TABLE s (a)",
			"CREATE TRIGGER t AFTER INSERT ON s BEGIN DELETE FROM " + table + "; END",
			"CREATE VIRTUAL TABLE g USING " + module + "(" + columns + ")",
		} {
			if _, err := conn.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %s: %v", module, q, err)
			}
		}
		if _, err := conn.ExecContext(ctx, "INSERT INTO s VALUES (1)"); err == nil {
			t.Errorf("%s: a trigger wrote to %s", module, table)
		}
	}
	conn := openDefensive(t, "fts3", "1")[0]
	for _, q := range []string{"CREATE TABLE f_stat (id INTEGER PRIMARY KEY, value BLOB)", "CREATE VIEW f_stat AS SELECT 1"} {
		if _, err := conn.ExecContext(ctx, q); err == nil {
			t.Errorf("%s: no error", q)
		}
	}
}

func TestDefensivePragmas(t *testing.T) {
	if _, n, _ := Version(); n < 3044000 {
		t.Skip("the mode covers less before SQLite 3.44.0")
	}
	ctx := context.Background()
	for _, test := range []struct{ name, value string }{
		{"writable_schema", "1"},
		{"journal_mode", "off"},
		{"schema_version", "1234"},
	} {
		for _, defensive := range []string{"0", "1"} {
			conn := openDefensive(t, "fts3", defensive)[0]
			if _, err := conn.ExecContext(ctx, "PRAGMA "+test.name+" = "+test.value); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := conn.QueryRowContext(ctx, "PRAGMA "+test.name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if (got == test.value) != (defensive == "0") {
				t.Errorf("_defensive=%s: %s is %s", defensive, test.name, got)
			}
		}
	}
}

// The tables themselves work as usual.
func TestDefensiveVirtualTables(t *testing.T) {
	ctx := context.Background()
	for _, module := range defensiveModules() {
		conn := openDefensive(t, module, "1")[0]
		queries := []string{
			"CREATE TABLE s (a)",
			"CREATE TRIGGER t AFTER INSERT ON s BEGIN INSERT INTO f(a) VALUES (new.a); END",
			"INSERT INTO s VALUES ('one two'), ('three')",
			"DROP TABLE s",
			"UPDATE f SET a = 'two' WHERE rowid = 3",
			"DELETE FROM f WHERE rowid = 1",
			"INSERT INTO f(f) VALUES ('optimize')",
			"INSERT INTO f(f) VALUES ('rebuild')",
			"INSERT INTO f(f) VALUES ('integrity-check')",
		}
		check := "SELECT group_concat(rowid) FROM (SELECT rowid FROM h WHERE h MATCH 'two' ORDER BY rowid)"
		if module == "rtree" {
			queries = []string{
				"CREATE TABLE s (id, x1, x2)",
				"CREATE TRIGGER t AFTER INSERT ON s BEGIN INSERT INTO f VALUES (new.id, new.x1, new.x2); END",
				"INSERT INTO s VALUES (2, 4, 5), (3, 6, 7)",
				"DROP TABLE s",
				"UPDATE f SET x2 = 8 WHERE id = 3",
				"DELETE FROM f WHERE id = 1",
			}
			check = "SELECT group_concat(id) FROM (SELECT id FROM h WHERE x2 > 4 ORDER BY id)"
		}
		queries = append(queries,
			"BEGIN", "DELETE FROM f", "SAVEPOINT s", "DROP TABLE f", "ROLLBACK TO s", "ROLLBACK",
			"ALTER TABLE f RENAME TO h",
			"VACUUM",
		)
		for _, q := range queries {
			if _, err := conn.ExecContext(ctx, q); err != nil {
				t.Errorf("%s: %s: %v", module, q, err)
			}
		}
		var got string
		if err := conn.QueryRowContext(ctx, check).Scan(&got); err != nil {
			t.Errorf("%s: %v", module, err)
		} else if got != "2,3" {
			t.Errorf("%s: got rows %s, want 2,3", module, got)
		}
		if _, err := conn.ExecContext(ctx, "DROP TABLE h"); err != nil {
			t.Errorf("%s: %v", module, err)
		}
		var left int
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&left); err != nil || left != 0 {
			t.Errorf("%s: %d tables left, error %v", module, left, err)
		}
	}
}

func TestDefensiveInvalid(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:?_defensive=maybe")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Ping(); err == nil || !strings.Contains(err.Error(), "_defensive") {
		t.Errorf("got error %v", err)
	}
}
