package application

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	healthPath = "/healthz"
	// envHealthFile names the file the health check of the Docker image reads the address from.
	envHealthFile = "FYLVO_HEALTH_FILE"
	startLimit    = time.Hour
)

// health tells whether the server does its work, without a login and without details. A slow
// disk is no fault: only a check that fails or hangs for longer than patience is.
type health struct {
	check                 func(ctx context.Context) error
	fresh, wait, patience time.Duration

	startUntil time.Time // a start that takes longer is unhealthy

	mu           sync.Mutex
	running      chan struct{} // closed at the end of the running check
	checkedAt    time.Time     // end of the last check
	startedAt    time.Time     // start of the running check
	failingSince time.Time
}

func newHealth(check func(ctx context.Context) error) *health {
	now := time.Now()
	return &health{check: check, fresh: 10 * time.Second, wait: 5 * time.Second, patience: time.Minute,
		startUntil: now.Add(startLimit)}
}

func (h *health) serve(w http.ResponseWriter, r *http.Request, ready bool) {
	status, body := http.StatusOK, "ok\n"
	if !ready {
		body = "starting\n"
		if time.Now().After(h.startUntil) {
			status, body = http.StatusServiceUnavailable, "unhealthy\n"
		}
	} else if !h.healthy(r.Context()) {
		status, body = http.StatusServiceUnavailable, "unhealthy\n"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// healthy checks anew when the last result is not fresh. There is one check at a time, however
// many ask.
func (h *health) healthy(ctx context.Context) bool {
	h.mu.Lock()
	if h.running == nil && time.Since(h.checkedAt) >= h.fresh {
		h.running, h.startedAt = make(chan struct{}), time.Now()
		go h.run(h.running, h.startedAt)
	}
	running := h.running
	h.mu.Unlock()

	if running != nil {
		select {
		case <-running:
		case <-time.After(h.wait):
		case <-ctx.Done():
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running != nil && time.Since(h.startedAt) >= h.patience {
		return false
	}
	return h.failingSince.IsZero() || time.Since(h.failingSince) < h.patience
}

func (h *health) run(done chan struct{}, started time.Time) {
	err := h.check(context.Background())
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.failingSince = time.Time{}
	} else if h.failingSince.IsZero() {
		h.failingSince = started
	}
	h.running, h.checkedAt = nil, time.Now()
	close(done)
}

// writeHealthAddress leaves the local address of /healthz to the health check of the Docker image.
func writeHealthAddress(scheme string, listener net.Listener) {
	path := os.Getenv(envHealthFile)
	if path == "" {
		return
	}
	// Nothing to ask over HTTP at a Unix socket: nothing is checked then.
	address := "-"
	if tcp, ok := listener.Addr().(*net.TCPAddr); ok {
		local := *tcp
		if local.IP.IsUnspecified() {
			local.IP = net.IPv4(127, 0, 0, 1)
		}
		address = scheme + "://" + local.String() + healthPath
	}
	_ = os.WriteFile(path, []byte(address), 0644)
}
