package manager

import (
	"io"
	"sync"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
)

// ErrUploadEnded is the answer to a part that comes after the completion failed, as to a finished session.
var ErrUploadEnded = serializer.NewError(serializer.CodeUploadSessionExpired, "", nil)

// UploadGate keeps the parts of one upload session from being written once its completion began. Every
// part was received then, so what still comes is a repeated one: it is read and dropped. The gate is held
// for single writes to the disk, never while waiting for the client, so a request that hangs holds
// nothing up, and the parts of a session are written side by side.
type UploadGate struct {
	requests int // guarded by uploadRequests

	mu             sync.RWMutex
	closed, failed bool
}

// set waits for the writes under way.
func (g *UploadGate) set(closed, failed bool) {
	g.mu.Lock()
	g.closed, g.failed = closed, failed
	g.mu.Unlock()
}

// Fail ends the session after its completion failed.
func (g *UploadGate) Fail() {
	g.set(true, true)
}

// Ended tells whether the completion of a session failed, now or before this gate was made.
func (g *UploadGate) Ended(session *fs.UploadSession) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.failed || (session.Completing && !g.closed)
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
		return len(p), nil
	}
	return g.w.Write(p)
}
