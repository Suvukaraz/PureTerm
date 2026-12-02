package session

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Suvukaraz/PureTerm/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func phase1Key(t *testing.T) ssh.PublicKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer.PublicKey()
}

func TestAutoAcceptNewNeverReplacesChangedHostKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	original, changed := phase1Key(t), phase1Key(t)
	host := "example.test:22"
	remote := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 22}
	hkm := NewHostKeyManager(path, true, nil)
	cb := hkm.HostKeyCallback()
	if err := cb(host, remote, original); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cb(host, remote, changed); err == nil {
		t.Fatal("changed key accepted automatically")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("trust store changed: %q, %v", after, err)
	}
	if err := cb(host, remote, original); err != nil {
		t.Fatal(err)
	}
}

func TestAutoAcceptDoesNotAcceptRevokedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	key := phase1Key(t)
	host := "example.test:22"
	line := "@revoked " + knownhosts.Line([]string{knownhosts.Normalize(host)}, key) + "\n"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	remote := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 22}
	if err := NewHostKeyManager(path, true, nil).HostKeyCallback()(host, remote, key); err == nil {
		t.Fatal("revoked key accepted")
	}
}

func TestAcceptNewRechecksTrustBeforePersisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	hkm := NewHostKeyManager(path, true, nil)
	remote := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 22}
	if err := hkm.acceptNew("example.test:22", remote, phase1Key(t)); err != nil {
		t.Fatal(err)
	}
	if err := hkm.acceptNew("example.test:22", remote, phase1Key(t)); err == nil {
		t.Fatal("conflicting trust accepted")
	}
}

type jumpCloseCounter struct{ n int }

func (c *jumpCloseCounter) Close() error { c.n++; return nil }

func TestJumpConnOwnsTransport(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	transport := &jumpCloseCounter{}
	c := &jumpConn{Conn: a, client: transport}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if transport.n != 1 {
		t.Fatalf("transport closed %d times", transport.n)
	}
	_ = b.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := b.Read(make([]byte, 1)); err == nil {
		t.Fatal("channel not closed")
	}
}

func TestJumpDialVerifiesHostKey(t *testing.T) {
	addr, _ := testSSHServer(t, "secret")
	host, portString, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portString)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	calls := 0
	conn, err := DialTransport(ctx, DialOptions{
		NetworkMode: "jump", Host: "example.test", Port: 22, Timeout: time.Second,
		Jump: config.ProxyJumpConfig{Host: host, Port: port, User: "test"}, JumpPassword: "secret",
		JumpHostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			calls++
			return errors.New("test: untrusted jump key")
		},
	})
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "untrusted jump key") || calls != 1 {
		t.Fatalf("expected rejection before forwarding, got %v; callback calls=%d", err, calls)
	}
}
