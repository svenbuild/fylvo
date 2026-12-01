package textextract

import (
	"fmt"
	"os"
	"os/exec"
	"runtime/debug"
	"syscall"
	"time"
)

const lowestPriority = 19

func init() {
	prepareProcess, limitProcess = prepareLinux, limitLinux
}

// prepareLinux: the process ends with the server.
func prepareLinux(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
}

// limitLinux limits the process it is called in, before it looks at a document.
func limitLinux(timeLimit time.Duration) error {
	// The other programs of the machine go first, also when memory runs out. The group is this
	// process with all its threads.
	_ = syscall.Setpriority(syscall.PRIO_PGRP, 0, lowestPriority)
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)

	debug.SetMaxStack(64 << 20)
	// The server's clock ends it before.
	seconds := uint64(timeLimit.Seconds()) + 1
	for what, limit := range map[int]uint64{
		syscall.RLIMIT_DATA:  memoryLimit,
		syscall.RLIMIT_CPU:   seconds,
		syscall.RLIMIT_FSIZE: 0,
		syscall.RLIMIT_CORE:  0,
	} {
		if err := syscall.Setrlimit(what, &syscall.Rlimit{Cur: limit, Max: limit}); err != nil {
			return fmt.Errorf("failed to set limit %d: %w", what, err)
		}
	}
	return nil
}
