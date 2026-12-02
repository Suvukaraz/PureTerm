package sftpsvc

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateDownloadName(t *testing.T) {
	invalid := []string{"", ".", "..", "../escape", "/absolute", `..\escape`, `folder\file`, "nul\x00byte"}
	if runtime.GOOS == "windows" {
		invalid = append(invalid, "C:escape", "file:stream", "NUL", "COM1", "trailing.", "trailing ")
	}
	for _, name := range invalid {
		if err := validateDownloadName(name); err == nil {
			t.Errorf("accepted unsafe name %q", name)
		}
	}
	for _, name := range []string{"config.ini", "äöü.txt", ".hidden", "two words"} {
		if err := validateDownloadName(name); err != nil {
			t.Errorf("rejected valid name %q: %v", name, err)
		}
	}
}

func TestDownloadRejectsSymlinkDestinationAndParent(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	outsideFile := filepath.Join(outside, "original")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "dirlink")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(base, "filelink")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, rel := range []string{filepath.Join("dirlink", "original"), "filelink", filepath.Join("..", "outside")} {
		if err := stageDownload(root, rel, strings.NewReader("overwrite"), nil, TransferOptions{}); err == nil {
			t.Errorf("unsafe destination accepted: %s", rel)
		}
	}
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != "keep" {
		t.Fatalf("outside file was modified: %q, %v", got, err)
	}
}

type brokenDownloadReader struct{ sent bool }

func (r *brokenDownloadReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "partial"), nil
	}
	return 0, io.ErrUnexpectedEOF
}

func TestFailedDownloadPreservesOriginalWithOrWithoutPartSuffix(t *testing.T) {
	for _, part := range []bool{false, true} {
		base := t.TempDir()
		original := filepath.Join(base, "config.ini")
		if err := os.WriteFile(original, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
		// A pre-existing conventional .part file must never be touched either.
		partName := original + ".part"
		if err := os.WriteFile(partName, []byte("unrelated"), 0600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatal(err)
		}
		err = stageDownload(root, "config.ini", &brokenDownloadReader{}, nil, TransferOptions{UsePartFiles: part})
		_ = root.Close()
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("got %v, want interrupted copy", err)
		}
		for path, want := range map[string]string{original: "original", partName: "unrelated"} {
			if got, err := os.ReadFile(path); err != nil || string(got) != want {
				t.Fatalf("%s: %q, %v; want %q", path, got, err, want)
			}
		}
		if entries, err := os.ReadDir(base); err != nil || len(entries) != 2 {
			t.Fatalf("temporary file leaked: %v, %v", entries, err)
		}
	}
}
