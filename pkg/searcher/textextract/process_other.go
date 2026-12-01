//go:build !linux

package textextract

import (
	"os/exec"
	"runtime/debug"
)

func prepareProcess(*exec.Cmd) {}

// limitProcess: the time limit of the server and the limit of parse's input hold here too.
func limitProcess() error {
	debug.SetMaxStack(64 << 20)
	return nil
}
