package session

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestHandshakeWatchdogClosesStalledConnection(t *testing.T) {
	c, peer := net.Pipe()
	defer peer.Close()
	defer c.Close()
	ctx := withHandshakeBudget(context.Background())
	stop := startHandshake(ctx, c, 40*time.Millisecond)
	done := make(chan error, 1)
	go func() { _, err := c.Read(make([]byte, 1)); done <- err }()
	select {
	case err := <-done:
		if err == nil || !stop() {
			t.Fatal("watchdog did not expire")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handshake stayed blocked")
	}
}

func TestHandshakeWatchdogPausesForPrompt(t *testing.T) {
	c, peer := net.Pipe()
	defer c.Close()
	defer peer.Close()
	ctx := withHandshakeBudget(context.Background())
	stop := startHandshake(ctx, c, 500*time.Millisecond)
	resume, ok := pausePrompt(ctx)
	if !ok {
		t.Fatal("prompt was rejected")
	}
	time.Sleep(650 * time.Millisecond)
	// The transport remains usable after longer than the original budget.
	_ = peer.SetWriteDeadline(time.Now().Add(time.Second))
	done := make(chan error, 1)
	go func() { _, err := peer.Write([]byte("x")); done <- err }()
	b := make([]byte, 1)
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c.Read(b); err != nil || b[0] != 'x' {
		t.Fatalf("paused read: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	resume()
	if stop() {
		t.Fatal("paused time was counted")
	}
}

func TestHandshakeWatchdogStopDoesNotCloseEstablishedTransport(t *testing.T) {
	c, p := net.Pipe()
	defer c.Close()
	defer p.Close()
	stop := startHandshake(context.Background(), c, 100*time.Millisecond)
	if stop() {
		t.Fatal("unexpected timeout")
	}
	time.Sleep(130 * time.Millisecond)
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	_, err := c.Read(make([]byte, 1))
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("want read deadline, got %v", err)
	}
}
