package manager

import (
	"io"
	"sync"

	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
)

// ErrUploadEnded is the answer to a part that comes after all parts are there, as to a finished session.
var ErrUploadEnded = serializer.NewError(serializer.CodeUploadSessionExpired, "", nil)

// UploadGate keeps the parts of one upload session from being written once its completion began. It is
// held for single writes to the disk, never while waiting for the client, so a request that hangs holds
// nothing up, and the parts of a session are written side by side.
type UploadGate struct {
	requests int // guarded by uploadRequests

	mu     sync.RWMutex
	closed bool
}

// Close waits for the writes under way and refuses all later ones.
func (g *UploadGate) Close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// Writer returns w behind the gate.
func (g *UploadGate) Writer(w io.Writer) io.Writer {
	return gatedWriter{g, w}
}

type gatedWriter struct {
	gate *UploadGate
	w    io.Writer
}

func (g gatedWriter) Write(p []byte) (int, error) {
	g.gate.mu.RLock()
	defer g.gate.mu.RUnlock()
	if g.gate.closed {
		return 0, ErrUploadEnded
	}
	return g.w.Write(p)
}
