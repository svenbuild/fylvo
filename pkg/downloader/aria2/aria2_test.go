package aria2

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/downloader"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader/aria2/rpc"
	"github.com/stretchr/testify/require"
)

type fixedStatus struct {
	rpc.Client
	status rpc.StatusInfo
}

func (f fixedStatus) TellStatus(string, ...string) (rpc.StatusInfo, error) { return f.status, nil }

// The piece map is one bit per piece, so a byte can be more than 0x7f.
func TestPieceMapKeepsHighBits(t *testing.T) {
	a := &aria2Client{caller: fixedStatus{status: rpc.StatusInfo{Status: "active", BitField: "ff807f01"}}}
	status, err := a.Info(context.Background(), &downloader.TaskHandle{ID: "1"})
	require.NoError(t, err)
	require.Equal(t, []byte{0xff, 0x80, 0x7f, 0x01}, status.Pieces)
}
