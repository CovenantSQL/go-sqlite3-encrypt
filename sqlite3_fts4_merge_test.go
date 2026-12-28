//go:build cgo && !libsqlite3

package sqlite3

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// With a savepoint after each write, where SQLite writes the buffered terms,
// the index must not depend on where the transactions end.
func TestFTS4NoMergeAtCommit(t *testing.T) {
	const docs = 20
	var index [2]string
	for i, commits := range []int{docs, 1} {
		db, err := sql.Open("sqlite3", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(query, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec("CREATE VIRTUAL TABLE t USING fts4(a)")
		exec("INSERT INTO t(t) VALUES ('automerge=2')")
		for doc := 0; doc < docs; doc++ {
			if doc%(docs/commits) == 0 {
				exec("BEGIN")
			}
			var text strings.Builder
			for word := 0; word < 3000; word++ {
				fmt.Fprintf(&text, "w%d ", (doc*7919+word*104729)%50021)
			}
			exec("INSERT INTO t VALUES (?)", text.String())
			exec("SAVEPOINT s")
			if doc%(docs/commits) == docs/commits-1 {
				exec("COMMIT")
			}
		}
		if err := db.QueryRow("SELECT group_concat(level || ' ' || idx || ' ' || end_block, ',') FROM (SELECT * FROM t_segdir ORDER BY level, idx)").Scan(&index[i]); err != nil {
			t.Fatal(err)
		}
	}
	if index[0] != index[1] {
		t.Errorf("segments differ:\n%d commits: %s\n1 commit: %s", docs, index[0], index[1])
	}
}

// The first merge of an FTS3 table creates its t_stat table. Only merges use
// that table, so later rows can be written without it.
func TestFTS3WriteWithoutStat(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, query := range []string{
		"CREATE VIRTUAL TABLE t USING fts3(a)",
		"INSERT INTO t(t) VALUES ('merge=1,2')",
		"DROP TABLE t_stat",
		"INSERT INTO t VALUES ('word')",
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM t WHERE t MATCH 'word'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("found %d rows, want 1", n)
	}
}
