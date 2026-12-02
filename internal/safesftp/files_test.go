package safesftp

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

type renameStub struct {
	extension                    bool
	statErr, posixErr, renameErr error
	posixCalls, renameCalls      int
}

func (s *renameStub) HasExtension(string) (string, bool) { return "1", s.extension }
func (s *renameStub) Lstat(string) (os.FileInfo, error)  { return nil, s.statErr }
func (s *renameStub) PosixRename(string, string) error   { s.posixCalls++; return s.posixErr }
func (s *renameStub) Rename(string, string) error        { s.renameCalls++; return s.renameErr }

func TestReplaceNeverFallsBackAfterPosixFailure(t *testing.T) {
	failed := errors.New("connection interrupted")
	c := &renameStub{extension: true, posixErr: failed}
	if err := replace(c, "new.part", "old"); !errors.Is(err, failed) {
		t.Fatalf("got %v, want %v", err, failed)
	}
	if c.posixCalls != 1 || c.renameCalls != 0 {
		t.Fatalf("unexpected calls: %+v", c)
	}
}

func TestReplaceWithoutExtensionRefusesExistingDestination(t *testing.T) {
	for _, statErr := range []error{nil, fs.ErrPermission} {
		c := &renameStub{statErr: statErr}
		if err := replace(c, "new.part", "old"); err == nil {
			t.Fatal("unsafe replacement succeeded")
		}
		if c.renameCalls != 0 || c.posixCalls != 0 {
			t.Fatalf("unexpected calls: %+v", c)
		}
	}
}

func TestReplaceWithoutExtensionAllowsNewDestination(t *testing.T) {
	c := &renameStub{statErr: fs.ErrNotExist}
	if err := replace(c, "new.part", "new"); err != nil {
		t.Fatal(err)
	}
	if c.renameCalls != 1 || c.posixCalls != 0 {
		t.Fatalf("unexpected calls: %+v", c)
	}
}
