//go:build cgo && !libsqlite3

package sqlite3

import (
	"context"
	"database/sql"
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

func TestDefensiveTrigger(t *testing.T) {
	for module, write := range map[string]string{
		"fts3": "INSERT INTO g(g) VALUES ('automerge=2')",
		"fts4": "INSERT INTO g VALUES ('two')",
	} {
		db, err := sql.Open("sqlite3", ":memory:?_defensive=1")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		for _, q := range []string{
			"CREATE TABLE g_stat (id INTEGER PRIMARY KEY, value BLOB)",
			"CREATE TRIGGER t AFTER INSERT ON g_stat BEGIN DELETE FROM f_content; END",
			"CREATE VIRTUAL TABLE f USING " + module + "(a)",
			"INSERT INTO f VALUES ('one')",
			"CREATE VIRTUAL TABLE g USING " + module + "(a)",
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("%s: %s: %v", module, q, err)
			}
		}
		if _, err := db.Exec(write); err == nil {
			t.Errorf("%s: %s: no error", module, write)
		}
		var n int
		if err := db.QueryRow("SELECT count(*) FROM f").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%s: f has %d rows, want 1", module, n)
		}
	}
}
