package indexer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/searcher"
	"github.com/meilisearch/meilisearch-go"
	"github.com/stretchr/testify/require"
)

// The text of a version the copy does not have is not taken over, and not written back either.
func TestCopyTakesOnlyTheVersionOfTheCopy(t *testing.T) {
	stored := []searcher.SearchDocument{{ID: "1_0", FileID: 1, OwnerID: 1, EntityID: 7, Text: "old"}, {ID: "1_1", FileID: 1, OwnerID: 1, EntityID: 8, ChunkIdx: 1, Text: "new"}}
	var written []searcher.SearchDocument
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/indexes/"+indexName+"/documents" {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &written)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"taskUid":1,"status":"enqueued"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": stored, "offset": 0, "limit": 100, "total": len(stored)})
	}))
	defer server.Close()
	m := &MeilisearchIndexer{client: meilisearch.New(server.URL, meilisearch.WithContentEncoding("", 0)), l: logging.NewConsoleLogger(logging.LevelError)}

	require.NoError(t, m.CopyByFileID(context.Background(), 1, 2, 3, 8))
	require.Len(t, written, 1)
	require.Equal(t, "2_1", written[0].ID)
	require.Equal(t, 2, written[0].FileID)

	written = nil
	require.Error(t, m.CopyByFileID(context.Background(), 1, 2, 3, 9))
	require.Empty(t, written)
}
