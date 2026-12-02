package session

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestReplacePreservesAliasesAndMarkers(t *testing.T) {
	_, p, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	old, err := ssh.NewSignerFromKey(p)
	if err != nil {
		t.Fatal(err)
	}
	_, p, err = ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	next, err := ssh.NewSignerFromKey(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "known_hosts")
	marker := "@cert-authority " + knownhosts.Line([]string{"other.example"}, old.PublicKey())
	data := knownhosts.Line([]string{"target.example", "alias.example"}, old.PublicKey()) + "\n" + marker + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	h := NewHostKeyManager(path, false, nil)
	if err := h.replace("target.example", next.PublicKey()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), knownhosts.Line([]string{"alias.example"}, old.PublicKey())) || !strings.Contains(string(got), marker) || !strings.Contains(string(got), knownhosts.Line([]string{"target.example"}, next.PublicKey())) {
		t.Fatalf("bad trust store: %s", got)
	}
}

func TestReplaceScannerErrorKeepsOriginal(t *testing.T) {
	_, p, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "known_hosts")
	old := "#" + strings.Repeat("x", (1<<20)+10) + "\n"
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if err := NewHostKeyManager(path, false, nil).replace("host", signer.PublicKey()); err == nil {
		t.Fatal("expected scanner error")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != old {
		t.Fatal("original was modified")
	}
}
