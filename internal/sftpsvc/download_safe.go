package sftpsvc

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pkg/sftp"
)

func stagingSuffix(opts TransferOptions) string {
	if opts.UsePartFiles {
		return ".part"
	}
	return ".tmp"
}

// validateDownloadName accepts only a single portable local filename component.
// A malicious SFTP server must not turn a directory entry into a local path.
func validateDownloadName(name string) error {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, "/\\\x00") || !filepath.IsLocal(name) ||
		(runtime.GOOS == "windows" && (strings.ContainsAny(name, `:<>"|?*`) || strings.TrimRight(name, ". ") != name)) {
		return fmt.Errorf("unsafe SFTP download name %q", name)
	}
	return nil
}

// ensureDownloadDir walks existing components without accepting symlinks.
// os.Root independently confines the actual operations to the chosen directory.
func ensureDownloadDir(root *os.Root, rel string) error {
	if rel == "." {
		return nil
	}
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("unsafe download directory %q", rel)
	}
	var current string
	for _, name := range strings.Split(rel, string(os.PathSeparator)) {
		if err := validateDownloadName(name); err != nil {
			return err
		}
		current = filepath.Join(current, name)
		info, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(current, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("unsafe download directory %q: not a real directory", current)
		}
	}
	return nil
}

func checkDownloadTarget(root *os.Root, rel string) error {
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("unsafe download path %q", rel)
	}
	if err := validateDownloadName(filepath.Base(rel)); err != nil {
		return err
	}
	if err := ensureDownloadDir(root, filepath.Dir(rel)); err != nil {
		return err
	}
	info, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsafe download destination %q: not a regular file", rel)
	}
	return nil
}

func downloadFile(client *sftp.Client, root *os.Root, j fileJob, opts TransferOptions) error {
	if err := checkDownloadTarget(root, j.dst); err != nil {
		return err
	}
	src, err := client.Open(j.src)
	if err != nil {
		return fmt.Errorf("%s: %w", j.src, err)
	}
	defer src.Close()
	return stageDownload(root, j.dst, src, j.fi, opts)
}

// stageDownload keeps any existing target intact on a failed read, write, sync,
// close or rename. The random, exclusively created sibling cannot collide with
// another transfer or overwrite a pre-existing .part symlink/file.
func stageDownload(root *os.Root, target string, src io.Reader, info os.FileInfo, opts TransferOptions) error {
	if err := checkDownloadTarget(root, target); err != nil {
		return err
	}
	staged := filepath.Join(filepath.Dir(target), ".pureterm-"+rand.Text()+stagingSuffix(opts))
	dst, err := root.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		_ = dst.Close()
		if !committed {
			_ = root.Remove(staged)
		}
	}()
	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	if opts.PreservePermissions {
		if err := dst.Chmod(info.Mode().Perm()); err != nil {
			return err
		}
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	if opts.PreserveTimestamps {
		if err := root.Chtimes(staged, info.ModTime(), info.ModTime()); err != nil {
			return err
		}
	}
	if err := checkDownloadTarget(root, target); err != nil {
		return err
	}
	if err := root.Rename(staged, target); err != nil {
		return err
	}
	committed = true
	return nil
}

func applyLocalDirMeta(root *os.Root, rel string, info os.FileInfo, opts TransferOptions) error {
	if err := ensureDownloadDir(root, rel); err != nil {
		return err
	}
	if opts.PreserveTimestamps {
		if err := root.Chtimes(rel, info.ModTime(), info.ModTime()); err != nil {
			return err
		}
	}
	if opts.PreservePermissions {
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Chmod(info.Mode().Perm())
	}
	return nil
}
