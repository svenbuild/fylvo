package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/stretchr/testify/require"
)

func TestAfterCommitWaitsForTheOutermostTransaction(t *testing.T) {
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	ran := 0

	AfterCommit(ctx, func() { ran++ })
	require.Equal(t, 1, ran, "no transaction: at once")

	sc := NewSettingClient(client, nil)
	_, outer, outerCtx, err := WithTx(ctx, sc)
	require.NoError(t, err)
	_, inner, innerCtx, err := WithTx(outerCtx, sc)
	require.NoError(t, err)
	AfterCommit(innerCtx, func() { ran++ })
	require.NoError(t, Commit(inner))
	require.Equal(t, 1, ran, "the inner commit is none")
	require.NoError(t, Commit(outer))
	require.Equal(t, 2, ran)

	AfterCommit(outerCtx, func() { ran++ })
	require.Equal(t, 3, ran, "after the commit: at once")

	_, tx, txCtx, err := WithTx(ctx, sc)
	require.NoError(t, err)
	AfterCommit(txCtx, func() { ran++ })
	require.NoError(t, Rollback(tx))
	AfterCommit(txCtx, func() { ran++ })
	require.Equal(t, 3, ran, "rolled back: never")
}
