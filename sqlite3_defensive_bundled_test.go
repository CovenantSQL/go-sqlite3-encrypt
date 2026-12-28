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

// A renamed virtual table can make a table with a trigger a shadow table that it
// does not use. The schema must stay readable.
func TestDefensiveRenameOverTrigger(t *testing.T) {
	ctx := context.Background()
	for args, table := range map[string]string{
		"fts3(a)":                 "g_docsize",
		"fts4(a, matchinfo=fts3)": "g_docsize",
		"fts4(content='', a)":     "g_content",
		"fts5(a, columnsize=0)":   "g_docsize",
		"fts5(a, content='')":     "g_content",
	} {
		if strings.HasPrefix(args, "fts5") && !compileOptionUsed("ENABLE_FTS5") {
			continue
		}
		conns := openDefensive(t, "rtree", "1")
		for _, q := range []string{
			"CREATE VIRTUAL TABLE e USING " + args,
			"CREATE TABLE " + table + " (x)",
			"CREATE TRIGGER t AFTER INSERT ON " + table + " BEGIN SELECT 1; END",
			"ALTER TABLE e RENAME TO g",
			"BEGIN", "CREATE TABLE s (a)", "ROLLBACK",
		} {
			if _, err := conns[0].ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %s: %v", args, q, err)
			}
		}
		for i, conn := range conns {
			if _, err := conn.ExecContext(ctx, "INSERT INTO g (rowid, a) VALUES (?, 'one')", i+1); err != nil {
				t.Errorf("%s, connection %d: %v", args, i, err)
			}
			if _, err := conn.ExecContext(ctx, "INSERT INTO "+table+" VALUES (1)"); err == nil {
				t.Errorf("%s, connection %d: wrote to %s", args, i, table)
			}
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
