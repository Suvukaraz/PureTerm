package sftpsvc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pkg/sftp"

	"github.com/Suvukaraz/PureTerm/internal/platform"
	"github.com/Suvukaraz/PureTerm/internal/safesftp"
)

// TransferOptions mirror the [sftp_browser] transfer preferences.
type TransferOptions struct {
	PreserveTimestamps  bool
	PreservePermissions bool
	// UsePartFiles chooses the staging suffix (.part vs .tmp). All transfers stage.
	UsePartFiles bool
	// Parallel is the maximum number of files copied at the same time (1-8),
	// counted across all transfers of all sessions.
	Parallel int
}

func DefaultTransferOptions() TransferOptions {
	return TransferOptions{PreserveTimestamps: true, PreservePermissions: true, UsePartFiles: true, Parallel: 3}
}

const (
	maxTransferDepth = 64
	maxParallel      = 8
)

func clampParallel(n int) int {
	if n < 1 {
		return 1
	}
	if n > maxParallel {
		return maxParallel
	}
	return n
}

// slotLimiter hands out transfer slots; the limit follows the latest setting, so
// a changed preference applies to transfers that start afterwards.
type slotLimiter struct {
	mu     sync.Mutex
	cond   *sync.Cond
	active int
	limit  int
}

func newSlotLimiter() *slotLimiter {
	l := &slotLimiter{limit: 1}
	l.cond = sync.NewCond(&l.mu)
	return l
}

func (l *slotLimiter) acquire(limit int) {
	l.mu.Lock()
	if limit != l.limit {
		l.limit = limit
		l.cond.Broadcast()
	}
	for l.active >= l.limit {
		l.cond.Wait()
	}
	l.active++
	l.mu.Unlock()
}

func (l *slotLimiter) release() {
	l.mu.Lock()
	l.active--
	l.cond.Broadcast()
	l.mu.Unlock()
}

// fileJob is one file of a transfer; folders are created while planning.
type fileJob struct {
	src, dst string
	fi       os.FileInfo
}

// dirMeta remembers a created folder whose permissions/times are applied after
// all files are written (writing files would change its modification time).
type dirMeta struct {
	path string
	fi   os.FileInfo
}

// errList collects errors of concurrently running jobs.
type errList struct {
	mu   sync.Mutex
	errs []string
}

func (e *errList) add(err error) {
	if err == nil {
		return
	}
	e.mu.Lock()
	e.errs = append(e.errs, err.Error())
	e.mu.Unlock()
}

// runJobs copies the files with up to opts.Parallel workers, each holding one of
// the manager's transfer slots while it copies.
func (m *SFTPManager) runJobs(jobs []fileJob, opts TransferOptions, copyFile func(fileJob) error, errs *errList) {
	limit := clampParallel(opts.Parallel)
	workers := limit
	if len(jobs) < workers {
		workers = len(jobs)
	}
	ch := make(chan fileJob)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range ch {
				m.slots.acquire(limit)
				errs.add(copyFile(job))
				m.slots.release()
			}
		}()
	}
	for _, job := range jobs {
		ch <- job
	}
	close(ch)
	wg.Wait()
}

// DownloadWithOptions downloads files and folders. Errors of single files are
// collected; the remaining files are still transferred.
func (m *SFTPManager) DownloadWithOptions(sftpID string, remotePaths []string, localDir string, opts TransferOptions) error {
	m.activeTransfers.Add(1)
	defer m.activeTransfers.Add(-1)
	client, err := m.getClient(sftpID)
	if err != nil {
		return err
	}
	if localDir == "" {
		return errors.New("no local target folder")
	}
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return err
	}
	// All local operations use a rooted filesystem, not unchecked absolute paths.
	root, err := os.OpenRoot(localDir)
	if err != nil {
		return err
	}
	defer root.Close()
	errs := &errList{}
	var jobs []fileJob
	var dirs []dirMeta
	for _, rp := range remotePaths {
		name := path.Base(rp)
		if err := validateDownloadName(name); err != nil {
			errs.add(err)
			continue
		}
		errs.add(planDownload(client, root, rp, name, &jobs, &dirs, 0))
	}
	m.runJobs(jobs, opts, func(j fileJob) error { return downloadFile(client, root, j, opts) }, errs)
	// Deepest folders first, so setting a parent's time is not undone by a child.
	for i := len(dirs) - 1; i >= 0; i-- {
		errs.add(applyLocalDirMeta(root, dirs[i].path, dirs[i].fi, opts))
	}
	return joinErrors(errs.errs)
}

// planDownload creates the local folders and lists the files to copy. Local
// paths are relative to root, and every server-provided name is one component.
func planDownload(client *sftp.Client, root *os.Root, remote, local string, jobs *[]fileJob, dirs *[]dirMeta, depth int) error {
	if depth > maxTransferDepth {
		return fmt.Errorf("%s: folder nesting too deep", remote)
	}
	fi, err := client.Stat(remote)
	if err != nil {
		return fmt.Errorf("%s: %w", remote, err)
	}
	if !fi.IsDir() {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file", remote)
		}
		if err := checkDownloadTarget(root, local); err != nil {
			return err
		}
		*jobs = append(*jobs, fileJob{src: remote, dst: local, fi: fi})
		return nil
	}
	if err := ensureDownloadDir(root, local); err != nil {
		return err
	}
	*dirs = append(*dirs, dirMeta{path: local, fi: fi})
	entries, err := client.ReadDir(remote)
	if err != nil {
		return fmt.Errorf("%s: %w", remote, err)
	}
	var errs []string
	for _, e := range entries {
		if err := validateDownloadName(e.Name()); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if err := planDownload(client, root, path.Join(remote, e.Name()), filepath.Join(local, e.Name()), jobs, dirs, depth+1); err != nil {
			errs = append(errs, err.Error())
		}
	}
	return joinErrors(errs)
}

// UploadWithOptions uploads local files and folders into remoteDir.
func (m *SFTPManager) UploadWithOptions(sftpID string, localPaths []string, remoteDir string, opts TransferOptions) error {
	m.activeTransfers.Add(1)
	defer m.activeTransfers.Add(-1)
	client, err := m.getClient(sftpID)
	if err != nil {
		return err
	}
	errs := &errList{}
	var jobs []fileJob
	var dirs []dirMeta
	for _, lp := range localPaths {
		errs.add(planUpload(client, lp, path.Join(remoteDir, filepath.Base(lp)), &jobs, &dirs, 0))
	}
	m.runJobs(jobs, opts, func(j fileJob) error { return uploadFile(client, j, opts) }, errs)
	for i := len(dirs) - 1; i >= 0; i-- {
		applyRemoteMeta(client, dirs[i].path, dirs[i].fi, opts)
	}
	return joinErrors(errs.errs)
}

// planUpload creates the remote folders and lists the files to copy.
func planUpload(client *sftp.Client, local, remote string, jobs *[]fileJob, dirs *[]dirMeta, depth int) error {
	if depth > maxTransferDepth {
		return fmt.Errorf("%s: folder nesting too deep", local)
	}
	fi, err := os.Stat(local)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		*jobs = append(*jobs, fileJob{src: local, dst: remote, fi: fi})
		return nil
	}
	if err := client.MkdirAll(remote); err != nil {
		return fmt.Errorf("%s: %w", remote, err)
	}
	*dirs = append(*dirs, dirMeta{path: remote, fi: fi})
	entries, err := os.ReadDir(local)
	if err != nil {
		return err
	}
	var errs []string
	for _, e := range entries {
		if err := planUpload(client, filepath.Join(local, e.Name()), path.Join(remote, e.Name()), jobs, dirs, depth+1); err != nil {
			errs = append(errs, err.Error())
		}
	}
	return joinErrors(errs)
}

func uploadFile(client *sftp.Client, j fileJob, opts TransferOptions) error {
	local, remote := j.src, j.dst
	src, err := os.Open(local)
	if err != nil {
		return err
	}
	defer src.Close()

	// Even when .part files are disabled, never truncate the destination.
	dst, staged, err := safesftp.CreateTemp(client, remote, stagingSuffix(opts))
	if err != nil {
		return fmt.Errorf("%s: %w", remote, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = client.Remove(staged)
		}
	}()
	// *sftp.File implements ReaderFrom with concurrent writes.
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return fmt.Errorf("%s: %w", remote, err)
	}
	if err := dst.Close(); err != nil {
		return err
	}
	applyRemoteMeta(client, staged, j.fi, opts)
	if err := safesftp.Replace(client, staged, remote); err != nil {
		return fmt.Errorf("%s: %w", remote, err)
	}
	committed = true
	return nil
}

func applyRemoteMeta(client *sftp.Client, remote string, fi os.FileInfo, opts TransferOptions) {
	if opts.PreservePermissions {
		_ = client.Chmod(remote, fi.Mode().Perm())
	}
	if opts.PreserveTimestamps {
		_ = client.Chtimes(remote, fi.ModTime(), fi.ModTime())
	}
}

func joinErrors(errs []string) error {
	if len(errs) == 0 {
		return nil
	}
	if len(errs) > 5 {
		errs = append(errs[:5], fmt.Sprintf("... and %d more", len(errs)-5))
	}
	return errors.New(strings.Join(errs, "\n"))
}

// DefaultDownloadDir resolves the configured download folder: explicit setting,
// else the system download folder (Windows) or the XDG download dir, else
// ~/Downloads, else the home directory.
func DefaultDownloadDir(configured string) string {
	home, _ := os.UserHomeDir()
	if configured != "" {
		if strings.HasPrefix(configured, "~/") && home != "" {
			return filepath.Join(home, configured[2:])
		}
		return configured
	}
	if dir := platform.DownloadsDir(); dir != "" {
		return dir
	}
	if xdg := xdgDownloadDir(home); xdg != "" {
		return xdg
	}
	if home == "" {
		return os.TempDir()
	}
	return filepath.Join(home, "Downloads")
}

func xdgDownloadDir(home string) string {
	if home == "" {
		return ""
	}
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	data, err := os.ReadFile(filepath.Join(cfg, "user-dirs.dirs"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "XDG_DOWNLOAD_DIR=") {
			continue
		}
		v := strings.Trim(strings.TrimPrefix(line, "XDG_DOWNLOAD_DIR="), `"`)
		return strings.ReplaceAll(v, "$HOME", home)
	}
	return ""
}
