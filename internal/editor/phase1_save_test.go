package editor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSafeSaveRejectsDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(missing, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := (LocalFS{}).WriteFile(link, []byte("new")); err == nil {
		t.Fatal("dangling symlink overwritten")
	}
	if target, err := os.Readlink(link); err != nil || target != missing {
		t.Fatalf("link changed: %q, %v", target, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("target unexpectedly created: %v", err)
	}
}

func TestSafeSaveCannotReplaceDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "original")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (LocalFS{}).WriteFile(dir, []byte("new")); err == nil {
		t.Fatal("directory replacement succeeded")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "keep" {
		t.Fatalf("original changed: %q, %v", got, err)
	}
}
