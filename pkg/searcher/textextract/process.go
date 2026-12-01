package textextract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Command is the argument with which this program parses one document: the document comes in
// through the standard input and its text goes out through the standard output. It opens no files
// and no connections.
const Command = "extract-text"

const exitUnsupported = 3

// Only Linux has limits that hold (process_linux.go). Elsewhere these are nil and nothing is read.
var (
	prepareProcess func(*exec.Cmd)
	limitProcess   func(time.Duration) error
)

// Limits of the process. Variables for the tests.
var (
	timeLimit = time.Minute
	// A PDF that takes longer counts as one that cannot be read.
	pdfTimeLimit = 10 * time.Second
	// memoryLimit counts what the process really can write to.
	memoryLimit uint64 = 512 << 20
)

func timeLimitOf(ext string) time.Duration {
	if ext == "pdf" {
		return pdfTimeLimit
	}
	return timeLimit
}

// Main is the program of the process. It returns the exit code.
func Main(ext string, in io.Reader, out io.Writer) int {
	if limitProcess == nil {
		return exitUnsupported
	}
	if err := limitProcess(timeLimitOf(ext)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	doc, err := io.ReadAll(io.LimitReader(in, maxDocument+1))
	if err == nil && len(doc) > maxDocument {
		err = errTooLarge
	}
	var res string
	if err == nil {
		res, err = parse(ext, doc)
	}
	if err == nil {
		_, err = io.WriteString(out, res)
	}
	switch {
	case errors.Is(err, ErrUnsupported):
		return exitUnsupported
	case err != nil:
		return 1
	}
	return 0
}

func extractInProcess(ctx context.Context, ext string, doc io.Reader) (string, error) {
	if prepareProcess == nil {
		return "", ErrUnsupported
	}
	server := ctx
	ctx, cancel := context.WithTimeout(ctx, timeLimitOf(ext))
	defer cancel()

	// This is the right program also after an update replaced its file.
	cmd := exec.CommandContext(ctx, "/proc/self/exe", Command, ext)
	// Nothing of the server's surroundings: they can hold secrets.
	cmd.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=256MiB", "GOTRACEBACK=none"}
	cmd.Stdin = doc
	out := &bounded{left: MaxText + 1}
	cmd.Stdout = out
	// Should the process be killed, nobody waits for its pipes.
	cmd.WaitDelay = 5 * time.Second
	prepareProcess(cmd)

	// The process ends with the thread that started it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ext == "pdf" && ctx.Err() != nil && server.Err() == nil:
		return "", fmt.Errorf("took too long: %w", ErrUnsupported)
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.As(err, &exit) && exit.ExitCode() == exitUnsupported:
		return "", ErrUnsupported
	case err != nil:
		return "", fmt.Errorf("the document could not be read: %w", err)
	}
	return strings.ToValidUTF8(out.buf.String(), ""), nil
}

// bounded keeps the beginning of what is written to it.
type bounded struct {
	buf  bytes.Buffer
	left int
}

func (b *bounded) Write(p []byte) (int, error) {
	n := min(len(p), b.left)
	b.left -= n
	b.buf.Write(p[:n])
	if n < len(p) {
		return n, io.ErrShortWrite
	}
	return n, nil
}
