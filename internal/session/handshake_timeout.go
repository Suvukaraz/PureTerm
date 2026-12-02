package session

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

var errHandshakeTimeout = errors.New("SSH handshake timed out")

type handshakeBudgetKey struct{}

// handshakeBudget uses a timer and closes the transport on expiry. A forwarded
// SSH channel does not necessarily implement SetDeadline, so deadlines alone
// cannot bound the target handshake. The timer never survives the handshake.
type handshakeBudget struct {
	mu         sync.Mutex
	conn       net.Conn
	timer      *time.Timer
	remaining  time.Duration
	since      time.Time
	generation uint64
	paused     int
	expired    bool
}

func withHandshakeBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, handshakeBudgetKey{}, &handshakeBudget{})
}

func budgetFrom(ctx context.Context) *handshakeBudget {
	b, _ := ctx.Value(handshakeBudgetKey{}).(*handshakeBudget)
	return b
}

// startHandshake returns a stop function that reports whether the watchdog
// expired. Calls for a jump host and the target are sequential.
func startHandshake(ctx context.Context, conn net.Conn, timeout time.Duration) func() bool {
	b := budgetFrom(ctx)
	if b == nil {
		b = &handshakeBudget{}
	}
	if timeout <= 0 {
		timeout = 40 * time.Second
	}
	b.mu.Lock()
	b.conn, b.remaining, b.expired, b.paused = conn, timeout, false, 0
	b.armLocked()
	b.mu.Unlock()
	return func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.disarmLocked()
		b.conn = nil
		return b.expired
	}
}

func (b *handshakeBudget) disarmLocked() {
	b.generation++
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

func (b *handshakeBudget) armLocked() {
	b.generation++
	gen := b.generation
	b.since = time.Now()
	b.timer = time.AfterFunc(b.remaining, func() {
		b.mu.Lock()
		if b.generation != gen || b.conn == nil {
			b.mu.Unlock()
			return
		}
		b.expired = true
		conn := b.conn
		b.mu.Unlock()
		_ = conn.Close()
	})
}

// pausePrompt returns a resume function, and false if the handshake already
// timed out. Before the handshake (e.g. passphrase for a key file) it is a no-op.
func pausePrompt(ctx context.Context) (func(), bool) {
	noop := func() {}
	b := budgetFrom(ctx)
	if b == nil {
		return noop, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil {
		return noop, true
	}
	if b.expired {
		return noop, false
	}
	if b.paused == 0 {
		b.remaining -= time.Since(b.since)
		if b.remaining < 0 {
			b.remaining = 0
		}
		b.disarmLocked()
	}
	b.paused++
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.conn == nil || b.paused == 0 {
			return
		}
		b.paused--
		if b.paused == 0 && !b.expired {
			b.armLocked()
		}
	}, true
}
