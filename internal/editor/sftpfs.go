package editor

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path"
	"strings"

	"github.com/Suvukaraz/PureTerm/internal/safesftp"
	"github.com/pkg/sftp"
)

// ErrConnectionClosed means the SSH/SFTP connection of a remote file is gone.
var ErrConnectionClosed = errors.New("the connection of this file is closed")

// remoteErr turns the different "connection is gone" errors into ErrConnectionClosed.
func remoteErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, sftp.ErrSSHFxNoConnection) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return ErrConnectionClosed
	}
	return err
}

// SFTPFS is a remote file system reached through an SFTP session.
type SFTPFS struct {
	Client *sftp.Client
}

func (s SFTPFS) Stat(p string) (FileInfo, error) {
	fi, err := s.Client.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return FileInfo{}, nil
	}
	if err != nil {
		return FileInfo{}, remoteErr(err)
	}
	return infoFrom(fi), nil
}

func (s SFTPFS) ReadFile(p string) ([]byte, error) {
	f, err := s.Client.Open(p)
	if err != nil {
		return nil, remoteErr(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	return data, remoteErr(err)
}

// WriteFile stages the complete content before replacing the target. It never
// truncates an existing file as a fallback. Remote symlinks are resolved before
// staging so that the link itself is preserved.
func (s SFTPFS) WriteFile(p string, data []byte) error {
	return remoteErr(s.writeFile(p, data))
}

func (s SFTPFS) writeFile(p string, data []byte) error {
	orig, err := s.Client.Lstat(p)
	for depth := 0; err == nil && orig.Mode()&fs.ModeSymlink != 0; depth++ {
		if depth >= 40 {
			return fmt.Errorf("too many symlinks resolving %s", p)
		}
		target, linkErr := s.Client.ReadLink(p)
		if linkErr != nil {
			return linkErr
		}
		if !path.IsAbs(target) {
			if i := strings.LastIndexByte(p, '/'); i >= 0 {
				target = p[:i+1] + target
			}
		}
		p = target
		orig, err = s.Client.Lstat(p)
		if err != nil {
			return fmt.Errorf("cannot safely resolve symlink target %s: %w", p, err)
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if orig != nil && !orig.Mode().IsRegular() {
		return fmt.Errorf("cannot safely replace non-regular remote file %s", p)
	}

	tmp, tmpName, err := safesftp.CreateTemp(s.Client, p, ".tmp")
	if err != nil {
		return fmt.Errorf("cannot stage safe save for %s: %w", p, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = s.Client.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if orig != nil {
		mode = orig.Mode().Perm()
	}
	if err := s.Client.Chmod(tmpName, mode); err != nil {
		return err
	}
	if orig != nil && !s.sameOwner(orig, tmpName) {
		return fmt.Errorf("cannot preserve owner when safely saving %s", p)
	}
	if err := safesftp.Replace(s.Client, tmpName, p); err != nil {
		return fmt.Errorf("cannot safely replace %s: %w", p, err)
	}
	ok = true
	return nil
}

// sameOwner gives tmp the owner of orig if needed and reports whether they match.
func (s SFTPFS) sameOwner(orig fs.FileInfo, tmp string) bool {
	o, ok := orig.Sys().(*sftp.FileStat)
	if !ok {
		return true
	}
	fi, err := s.Client.Stat(tmp)
	if err != nil {
		return false
	}
	t, ok := fi.Sys().(*sftp.FileStat)
	if !ok {
		return true
	}
	if o.UID == t.UID && o.GID == t.GID {
		return true
	}
	return s.Client.Chown(tmp, int(o.UID), int(o.GID)) == nil
}
