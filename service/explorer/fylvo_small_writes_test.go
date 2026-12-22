package explorer

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

type pieces struct {
	bytes.Buffer
	sizes []int
	left  int
}

func (p *pieces) Write(b []byte) (int, error) {
	if p.left -= len(b); p.left < 0 {
		return 0, errors.New("the client has gone")
	}
	p.sizes = append(p.sizes, len(b))
	return p.Buffer.Write(b)
}

func TestSmallWrites(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789"), 15_000)
	out := &pieces{left: 1 << 20}
	n, err := smallWrites{out}.Write(content)
	require.NoError(t, err)
	require.Equal(t, len(content), n)
	require.True(t, bytes.Equal(content, out.Bytes()))
	require.Equal(t, []int{65536, 65536, 18928}, out.sizes)

	out = &pieces{left: 100_000}
	n, err = smallWrites{out}.Write(content)
	require.Error(t, err)
	require.Equal(t, 65536, n)
}
