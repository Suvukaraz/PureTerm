package editor

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDirectSaveDetectsSameSizeAndTimestampChange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.txt")
	if err := os.WriteFile(p, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager()
	fsys := LocalFS{}
	stamp := time.Unix(1600000000, 0)
	if err := os.Chtimes(p, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	r, text, err := m.LoadText(fsys, p, "", false)
	if err != nil || text != "old" || r.Digest == "" {
		t.Fatalf("load: %v %q %#v", err, text, r)
	}
	if err = os.WriteFile(p, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(p, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	o := SaveOptions{ExpectedExists: true, ExpectedSize: r.Size, ExpectedModTime: r.ModTime, ExpectedDigest: r.Digest}
	res, err := m.SaveText(fsys, p, "mine", o)
	if err != nil || !res.Conflict {
		t.Fatalf("missing content conflict: %#v %v", res, err)
	}
	if got, _ := os.ReadFile(p); string(got) != "new" {
		t.Fatal("external edit was overwritten")
	}
	o.Force = true
	res, err = m.SaveText(fsys, p, "mine", o)
	if err != nil || res.Conflict || res.Digest != digest([]byte("mine")) {
		t.Fatalf("force: %#v %v", res, err)
	}
}

func TestDirectSaveDetectsDeletedFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "deleted.txt")
	if err := os.WriteFile(p, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager()
	fsys := LocalFS{}
	r, _, err := m.LoadText(fsys, p, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(p); err != nil {
		t.Fatal(err)
	}
	res, err := m.SaveText(fsys, p, "mine", SaveOptions{ExpectedExists: true, ExpectedSize: r.Size, ExpectedModTime: r.ModTime, ExpectedDigest: r.Digest})
	if err != nil || !res.Conflict {
		t.Fatalf("missing deletion conflict: %#v %v", res, err)
	}
	if _, err = os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("deleted file was recreated")
	}
}

func TestExplicitExistenceAtEpoch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "epoch.txt")
	if err := os.WriteFile(p, nil, 0600); err != nil {
		t.Fatal(err)
	}
	epoch := time.Unix(0, 0)
	if err := os.Chtimes(p, epoch, epoch); err != nil {
		t.Skip(err)
	}
	m := NewManager()
	r, _, err := m.LoadText(LocalFS{}, p, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if r.ModTime != 0 {
		t.Skip("filesystem cannot represent epoch")
	}
	res, err := m.SaveText(LocalFS{}, p, "ok", SaveOptions{ExpectedExists: true})
	if err != nil || res.Conflict {
		t.Fatalf("epoch file rejected: %#v %v", res, err)
	}
}

func FuzzNormalizeNewlines(f *testing.F) {
	f.Add("a\r\nb\rc\n")
	f.Fuzz(func(t *testing.T, s string) {
		n := NormalizeNewlines(s)
		if NormalizeNewlines(n) != n {
			t.Fatal("normalization not idempotent")
		}
		for _, r := range n {
			if r == '\r' {
				t.Fatal("CR remains")
			}
		}
	})
}
