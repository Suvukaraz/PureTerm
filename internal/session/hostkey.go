package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/Suvukaraz/PureTerm/internal/events"
)

// knownHostsMu serialises all reads/writes of known_hosts within this process.
var knownHostsMu sync.Mutex

type HostKeyManager struct {
	knownHostsPath string
	autoAccept     bool
	emitter        EventEmitter
	prompter       Prompter
	tmpID          string
}

func NewHostKeyManager(knownHostsPath string, autoAccept bool, emitter EventEmitter) *HostKeyManager {
	if knownHostsPath == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			knownHostsPath = filepath.Join(home, ".ssh", "known_hosts")
		}
	}
	return &HostKeyManager{
		knownHostsPath: knownHostsPath,
		autoAccept:     autoAccept,
		emitter:        emitter,
	}
}

// WithPrompter enables interactive host key decisions for the given session.
func (hkm *HostKeyManager) WithPrompter(p Prompter, tmpID string) *HostKeyManager {
	hkm.prompter = p
	hkm.tmpID = tmpID
	return hkm
}

// FingerprintSHA256 formats the SHA256 fingerprint of a public key as "SHA256:...".
func FingerprintSHA256(pubKey ssh.PublicKey) string {
	hash := sha256.Sum256(pubKey.Marshal())
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(hash[:])
}

// HostKeyCallback verifies host keys against known_hosts. Auto-accept applies
// only to new hosts; a changed key is never accepted automatically.
func (hkm *HostKeyManager) HostKeyCallback() ssh.HostKeyCallback {
	return hkm.HostKeyCallbackContext(context.Background())
}

func (hkm *HostKeyManager) HostKeyCallbackContext(ctx context.Context) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		addr := knownhosts.Normalize(hostname)

		knownHostsMu.Lock()
		checkErr := hkm.check(hostname, remote, key)
		knownHostsMu.Unlock()
		if checkErr == nil {
			return nil
		}

		var keyErr *knownhosts.KeyError
		if !errors.As(checkErr, &keyErr) {
			// A revoked key or an unreadable/malformed trust store is not a new host.
			return fmt.Errorf("host key verification failed for %s: %w", addr, checkErr)
		}
		changed := len(keyErr.Want) > 0

		fingerprint := FingerprintSHA256(key)
		if hkm.autoAccept {
			if changed {
				return fmt.Errorf("host key verification failed for %s (key changed); disable auto-accept to review the new fingerprint", addr)
			}
			if err := hkm.acceptNew(hostname, remote, key); err != nil {
				return err
			}
			hkm.status("HOSTKEY:accepted by configuration")
			return nil
		}

		if changed {
			resp, err := ask(ctx, hkm.prompter, PromptRequest{
				TmpID: hkm.tmpID,
				Kind:  "hostkey-changed",
				Title: "WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!",
				Message: fmt.Sprintf("The %s host key of %s has changed.\nSomeone could be eavesdropping on you right now (man-in-the-middle attack), or the host key has just been changed.\n\nNew fingerprint: %s\nOffending entries in: %s",
					key.Type(), addr, fingerprint, hkm.knownHostsPath),
				Options: []string{"Replace key and connect", "Cancel"},
			})
			if err != nil || resp.Choice != "Replace key and connect" {
				return fmt.Errorf("host key verification failed for %s (key changed)", addr)
			}
			return hkm.replaceVerified(hostname, remote, key, keyErr)
		}

		resp, err := ask(ctx, hkm.prompter, PromptRequest{
			TmpID: hkm.tmpID,
			Kind:  "hostkey-unknown",
			Title: "Unknown host key",
			Message: fmt.Sprintf("The authenticity of host '%s' can't be established.\n%s key fingerprint is %s.\nAre you sure you want to continue connecting?",
				addr, key.Type(), fingerprint),
			Options: []string{"Accept and save", "Accept once", "Reject"},
		})
		if err != nil {
			return fmt.Errorf("host key for %s rejected", addr)
		}
		switch resp.Choice {
		case "Accept and save":
			return hkm.acceptNew(hostname, remote, key)
		case "Accept once":
			knownHostsMu.Lock()
			defer knownHostsMu.Unlock()
			err := hkm.check(hostname, remote, key)
			var unknown *knownhosts.KeyError
			if err == nil || (errors.As(err, &unknown) && len(unknown.Want) == 0) {
				return nil
			}
			return fmt.Errorf("host trust changed while waiting for confirmation: %w", err)
		default:
			return fmt.Errorf("host key for %s rejected", addr)
		}
	}
}

func (hkm *HostKeyManager) check(hostname string, remote net.Addr, key ssh.PublicKey) error {
	if hkm.knownHostsPath == "" {
		return errors.New("cannot locate known_hosts without a home directory")
	}
	if _, err := os.Stat(hkm.knownHostsPath); os.IsNotExist(err) {
		return &knownhosts.KeyError{}
	}
	cb, err := knownhosts.New(hkm.knownHostsPath)
	if err != nil {
		return err
	}
	return cb(hostname, remote, key)
}

func (hkm *HostKeyManager) status(text string) {
	if hkm.emitter != nil && hkm.tmpID != "" {
		hkm.emitter.Emit(events.SessionStatus, map[string]any{"tmpID": hkm.tmpID, "code": "HOSTKEY", "text": text})
	}
}

// add appends a known_hosts line for addr and fails if trust cannot be persisted.
func (hkm *HostKeyManager) add(addr string, key ssh.PublicKey) error {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()
	return hkm.addLocked(addr, key)
}

// acceptNew rechecks trust under the same lock used for persistence. Another
// session may have established a different key while this one was prompting.
func (hkm *HostKeyManager) acceptNew(hostname string, remote net.Addr, key ssh.PublicKey) error {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()
	err := hkm.check(hostname, remote, key)
	if err == nil {
		return nil
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) || len(keyErr.Want) != 0 {
		return fmt.Errorf("host key changed or trust store became unavailable: %w", err)
	}
	return hkm.addLocked(knownhosts.Normalize(hostname), key)
}

func (hkm *HostKeyManager) addLocked(addr string, key ssh.PublicKey) error {
	data, err := os.ReadFile(hkm.knownHostsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read known_hosts: %w", err)
	}
	if len(data) != 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	data = append(data, knownhosts.Line([]string{addr}, key)+"\n"...)
	return hkm.writeKnownHostsLocked(data)
}

// appendKey is kept for callers/tests that add a key directly.
func (hkm *HostKeyManager) appendKey(addr string, key ssh.PublicKey) error {
	return hkm.add(addr, key)
}

// replace is the explicit replacement operation used by callers/tests.
func (hkm *HostKeyManager) replace(addr string, key ssh.PublicKey) error {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()
	return hkm.replaceLocked(addr, key, nil)
}

// replaceVerified refuses to overwrite a different trust decision made while
// the user was answering the prompt. Non-exact (wildcard, CA) records must be
// edited manually: removing them could change trust for unrelated hosts.
func (hkm *HostKeyManager) replaceVerified(hostname string, remote net.Addr, key ssh.PublicKey, expected *knownhosts.KeyError) error {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()
	err := hkm.check(hostname, remote, key)
	if err == nil {
		return nil
	}
	var current *knownhosts.KeyError
	if !errors.As(err, &current) || len(current.Want) == 0 || len(current.Want) != len(expected.Want) {
		return fmt.Errorf("known_hosts changed during confirmation: %w", err)
	}
	required := make(map[int]bool)
	for _, now := range current.Want {
		matched := false
		for _, old := range expected.Want {
			if old.Filename == now.Filename && old.Line == now.Line && bytes.Equal(old.Key.Marshal(), now.Key.Marshal()) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("known_hosts changed during confirmation: %w", err)
		}
		required[now.Line] = true
	}
	return hkm.replaceLocked(knownhosts.Normalize(hostname), key, required)
}

func (hkm *HostKeyManager) replaceLocked(addr string, key ssh.PublicKey, required map[int]bool) error {
	data, err := os.ReadFile(hkm.knownHostsPath)
	if err != nil {
		return fmt.Errorf("read known_hosts: %w", err)
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line, removed := withoutHost(sc.Text(), addr)
		if required[lineNo] && !removed {
			return fmt.Errorf("known_hosts line %d is not an exact host entry; edit it manually", lineNo)
		}
		if removed && line == "" {
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("scan known_hosts: %w", err)
	}
	out.WriteString(knownhosts.Line([]string{addr}, key) + "\n")
	return hkm.writeKnownHostsLocked(out.Bytes())
}

// withoutHost preserves other aliases and all special marker entries.
func withoutHost(line, addr string) (string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], "@") {
		return line, false
	}
	// A mixed exact/pattern entry can still match after removing the alias.
	// Leave it untouched so replaceVerified requires manual editing.
	if strings.ContainsAny(fields[0], "*?!") {
		return line, false
	}
	var keep []string
	removed := false
	for _, h := range strings.Split(fields[0], ",") {
		if h == addr || (strings.HasPrefix(h, "|1|") && hashedMatches(h, addr)) {
			removed = true
		} else {
			keep = append(keep, h)
		}
	}
	if !removed {
		return line, false
	}
	if len(keep) == 0 {
		return "", true
	}
	return strings.Replace(line, fields[0], strings.Join(keep, ","), 1), true
}

func lineMatchesHost(line, addr string) bool {
	_, removed := withoutHost(line, addr)
	return removed
}

// writeKnownHostsLocked stages the entire trust store before replacement; a
// failed write leaves the old file untouched. It preserves an existing symlink.
func (hkm *HostKeyManager) writeKnownHostsLocked(data []byte) error {
	target := hkm.knownHostsPath
	if target == "" {
		return errors.New("known_hosts path is unavailable")
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if fi, statErr := os.Lstat(target); statErr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("known_hosts is a dangling symlink")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".known_hosts-pureterm-*")
	if err != nil {
		return fmt.Errorf("stage known_hosts: %w", err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), target); err != nil {
		return fmt.Errorf("replace known_hosts: %w", err)
	}
	return nil
}

// hashedMatches checks an OpenSSH hashed host entry "|1|salt|hash" against addr.
func hashedMatches(entry, addr string) bool {
	parts := strings.Split(entry, "|")
	if len(parts) != 4 {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	return hmacSHA1Base64(salt, addr) == parts[3]
}

func hmacSHA1Base64(key []byte, msg string) string {
	mac := hmac.New(sha1.New, key)
	mac.Write([]byte(msg))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
