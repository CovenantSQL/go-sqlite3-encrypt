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
