package dbfs

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/require"
)

// Fylvo: an upload that declares a negative size would lower the storage the user is
// counted for. It is refused, for a new file and for a new version alike.
func TestUploadWithNegativeSizeIsRefused(t *testing.T) {
	e := newSharedFolderEnv(t)
	before := e.reload(e.owner).Storage

	err := e.tryUpload(e.as(e.owner), e.uri("cloudreve://my/new.txt"), -1099511627776, nil)
	requireCode(t, err, serializer.CodeParamErr)

	err = e.tryUploadVersion(e.as(e.owner), e.uri("cloudreve://my/Shared/doc.txt"), -1099511627776)
	requireCode(t, err, serializer.CodeParamErr)

	require.Equal(t, before, e.reload(e.owner).Storage)
	require.NotZero(t, before)
	e.requireMissing("cloudreve://my/new.txt")
}
