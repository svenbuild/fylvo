package dbfs

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/stretchr/testify/require"
)

// queries counts the statements of all test databases.
var queries atomic.Int64

func countQueries(driver dialect.Driver) dialect.Driver {
	return dialect.DebugWithContext(driver, func(_ context.Context, v ...any) {
		if text := fmt.Sprint(v...); strings.Contains(text, "Query") || strings.Contains(text, "Exec") {
			queries.Add(1)
		}
	})
}

// Naming the files and versions of a batch costs a few queries more at most (a copy reads its sources again) than not naming them.
// FYLVO_QUERY_FILES is the number of files (the report was made with 1000).
func TestNamingFilesCostsNoQueryPerFile(t *testing.T) {
	n := 50
	if raw := os.Getenv("FYLVO_QUERY_FILES"); raw != "" {
		_, err := fmt.Sscan(raw, &n)
		require.NoError(t, err)
	}
	for name, change := range changes {
		if name == "rename" {
			continue
		}
		var counts [2]int64
		for i := range counts {
			e := newSharedFolderEnv(t)
			uris, raws, ids := []*fs.URI{}, []string{}, map[string]int{}
			for k := 0; k < n; k++ {
				raw := fmt.Sprintf("cloudreve://my/Shared/%d.txt", k)
				e.upload(e.as(e.owner), raw, 1)
				uris, raws = append(uris, e.uri(raw)), append(raws, raw)
				ids[raw] = e.id(raw)
			}
			ctx := e.ctx
			if i == 1 {
				ctx = e.expectingVersions(e.expecting(ids), raws...)
			}
			f := e.as(e.owner)
			before := queries.Load()
			require.NoError(t, change(ctx, f, uris))
			counts[i] = queries.Load() - before
		}
		t.Log(name, n, "files: without", counts[0], "with ids and versions", counts[1])
		require.LessOrEqual(t, counts[1], counts[0]+4, name)
	}
}
