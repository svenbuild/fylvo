//go:build !windows

package cmd

import (
	"os"
	"os/signal"
	"runtime/pprof"
	"syscall"
)

// Fylvo: SIGUSR1 writes the stacks of all goroutines to the standard error output, and the
// server keeps running (docker kill -s USR1 <container>; the stacks are in docker logs).
func watchStackDump() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	go func() {
		for range signals {
			os.Stderr.WriteString("=== goroutine dump (SIGUSR1) ===\n")
			pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
			os.Stderr.WriteString("=== end of goroutine dump ===\n")
		}
	}()
}
