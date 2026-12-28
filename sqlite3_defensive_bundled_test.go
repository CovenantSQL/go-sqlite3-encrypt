//go:build cgo && !libsqlite3

package sqlite3

import (
	"context"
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
