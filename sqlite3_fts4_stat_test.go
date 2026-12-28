//go:build cgo && !libsqlite3

package sqlite3

import (
	"database/sql"
	"testing"
)

// FTS3 and FTS4 tables do not take over a %_stat table or view that exists
// before them, neither when they are created nor when they are renamed.
func TestFTS4ExistingStat(t *testing.T) {
	for _, module := range []string{"fts3", "fts4"} {
		for kind, stat := range map[string]string{
			"TABLE": "g_stat (id INTEGER PRIMARY KEY, value BLOB)",
			"VIEW":  "g_stat AS SELECT 1 AS id, 2 AS value",
		} {
			for _, q := range []string{
				"CREATE VIRTUAL TABLE g USING " + module + "(a)",
				"ALTER TABLE f RENAME TO g",
			} {
				for _, defensive := range []string{"0", "1"} {
					db, err := sql.Open("sqlite3", ":memory:?_defensive="+defensive)
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					db.SetMaxOpenConns(1)
					exec := func(query string) {
						t.Helper()
						if _, err := db.Exec(query); err != nil {
							t.Fatalf("%s, %s, %s: %s: %v", module, kind, q, query, err)
						}
					}
					exec("CREATE " + kind + " " + stat)
					exec("CREATE VIRTUAL TABLE f USING " + module + "(a)")
					exec("INSERT INTO f VALUES ('one')")
					if _, err := db.Exec(q); err == nil {
						t.Errorf("%s, %s, _defensive=%s: %s: no error", module, kind, defensive, q)
						continue
					}

					// An FTS3 table makes its own %_stat table at the first merge.
					exec("INSERT INTO f(f) VALUES ('merge=4,2')")
					exec("DROP " + kind + " g_stat")
					exec("ALTER TABLE f RENAME TO g")
					exec("INSERT INTO g(g) VALUES ('merge=4,2')")
					exec("CREATE VIRTUAL TABLE f USING " + module + "(a)")
					exec("SELECT * FROM g_stat")
					var n int
					if err := db.QueryRow("SELECT count(*) FROM g WHERE g MATCH 'one'").Scan(&n); err != nil {
						t.Fatal(err)
					}
					if n != 1 {
						t.Errorf("%s, %s, %s: found %d rows, want 1", module, kind, q, n)
					}
				}
			}
		}
	}
}

// The table that is renamed is not in the way of its new name.
func TestFTS3RenameFromStat(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"CREATE VIRTUAL TABLE g_stat USING fts3(a)",
		"ALTER TABLE g_stat RENAME TO g",
		"INSERT INTO g VALUES ('one')",
		"INSERT INTO g(g) VALUES ('merge=4,2')",
		"SELECT * FROM g_stat",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}
