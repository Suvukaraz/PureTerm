package safesftp

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/pkg/sftp"
)

// CreateTemp reserves a unique sibling, initially private. No data is sent
// before permissions have been restricted; existing files are never opened.
func CreateTemp(client *sftp.Client, target, suffix string) (*sftp.File, string, error) {
	prefix := ""
	if i := strings.LastIndexByte(target, '/'); i >= 0 {
		prefix = target[:i+1]
	}
	name := prefix + ".pureterm-" + rand.Text() + suffix
	f, err := client.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return nil, "", err
	}
	if err := client.Chmod(name, 0600); err != nil {
		_ = f.Close()
		_ = client.Remove(name)
		return nil, "", err
	}
	return f, name, nil
}

// Replace uses atomic POSIX rename where available. A server without that
// extension may create a new destination using standard SFTP rename, but may
// not replace an existing one. Never remove the destination as a fallback.
func Replace(client *sftp.Client, staged, target string) error {
	return replace(client, staged, target)
}

type renameClient interface {
	HasExtension(string) (string, bool)
	Lstat(string) (os.FileInfo, error)
	PosixRename(string, string) error
	Rename(string, string) error
}

func replace(client renameClient, staged, target string) error {
	if _, ok := client.HasExtension("posix-rename@openssh.com"); ok {
		return client.PosixRename(staged, target)
	}
	if _, err := client.Lstat(target); err == nil {
		return fmt.Errorf("cannot safely replace %s: SFTP server does not support POSIX rename", target)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// SFTP v3 RENAME must fail if newpath exists, including a concurrent create.
	return client.Rename(staged, target)
}
