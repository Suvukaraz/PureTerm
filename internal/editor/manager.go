package editor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// ChunkSize is the maximum text size (bytes of UTF-8) of one transfer chunk
// between the backend and the editor window.
const ChunkSize = 4 << 20

// LoadResult describes a file read into memory; its text is fetched with ReadChunk.
type LoadResult struct {
	LoadID           string `json:"loadId"`
	Size             int64  `json:"size"`
	ModTime          int64  `json:"modTime"`
	Digest           string `json:"digest,omitempty"` // SHA-256 of original bytes
	Encoding         string `json:"encoding"`
	LineEnding       string `json:"lineEnding"`
	MixedLineEndings bool   `json:"mixedLineEndings"`
	// Binary is set when the file looks binary and allowBinary was false; nothing
	// is loaded then.
	Binary bool `json:"binary"`
}

// Chunk is one piece of a loaded text.
type Chunk struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

// SaveOptions control CommitSave.
type SaveOptions struct {
	Encoding   string `json:"encoding"`
	LineEnding string `json:"lineEnding"`
	// ExpectedExists explicitly distinguishes an existing empty file dated at
	// the Unix epoch from a new file. Legacy callers may still supply a nonzero
	// ExpectedModTime. ExpectedDigest checks even same-size, same-time edits.
	ExpectedExists  bool   `json:"expectedExists"`
	ExpectedModTime int64  `json:"expectedModTime"`
	ExpectedSize    int64  `json:"expectedSize"`
	ExpectedDigest  string `json:"expectedDigest,omitempty"`
	// Force writes even when the file changed on disk.
	Force bool `json:"force"`
}

// SaveResult is the outcome of CommitSave.
type SaveResult struct {
	// Conflict: the file was changed elsewhere since it was loaded; nothing was written.
	Conflict bool   `json:"conflict"`
	Size     int64  `json:"size"`
	ModTime  int64  `json:"modTime"`
	Digest   string `json:"digest,omitempty"`
}

type pendingLoad struct {
	text   string
	offset int
}

// Manager holds texts between Load and the last ReadChunk, and save buffers
// between BeginSave and CommitSave.
type Manager struct {
	mu     sync.Mutex
	saveMu sync.Mutex // serialize conflict check + write within this manager
	nextID uint64
	loads  map[string]*pendingLoad
	saves  map[string]*strings.Builder
}

func NewManager() *Manager {
	return &Manager{loads: map[string]*pendingLoad{}, saves: map[string]*strings.Builder{}}
}

func (m *Manager) newID() string {
	m.nextID++
	return strconv.FormatUint(m.nextID, 10)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// LoadText is the native, direct path: no intermediate manager buffer or
// reassembly of chunks. It still loads the whole document for the editor.
func (m *Manager) LoadText(fsys FS, path, enc string, allowBinary bool) (LoadResult, string, error) {
	info, err := fsys.Stat(path)
	if err != nil {
		return LoadResult{}, "", err
	}
	if !info.Exists {
		return LoadResult{}, "", fmt.Errorf("%s does not exist", path)
	}
	if info.IsDir {
		return LoadResult{}, "", fmt.Errorf("%s is a folder", path)
	}
	raw, err := fsys.ReadFile(path)
	if err != nil {
		return LoadResult{}, "", err
	}
	after, err := fsys.Stat(path)
	if err != nil {
		return LoadResult{}, "", err
	}
	if !after.Exists || after.IsDir || after.ModTime != info.ModTime || after.Size != info.Size || int64(len(raw)) != after.Size {
		return LoadResult{}, "", fmt.Errorf("%s changed while being read; reload it", path)
	}
	res := LoadResult{Size: int64(len(raw)), ModTime: info.ModTime}
	if !allowBinary && LooksBinary(raw) {
		res.Binary = true
		return res, "", nil
	}
	res.Digest = digest(raw)
	text, usedEnc, err := Decode(raw, enc)
	if err != nil {
		return LoadResult{}, "", err
	}
	res.Encoding = usedEnc
	res.LineEnding, res.MixedLineEndings = DetectLineEnding(text)
	return res, NormalizeNewlines(text), nil
}

// Load retains the chunk interface for existing callers and tests.
func (m *Manager) Load(fsys FS, path, enc string, allowBinary bool) (LoadResult, error) {
	res, text, err := m.LoadText(fsys, path, enc, allowBinary)
	if err != nil || res.Binary {
		return res, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	res.LoadID = m.newID()
	m.loads[res.LoadID] = &pendingLoad{text: text}
	return res, nil
}

// ReadChunk returns the next piece of a loaded text (never splitting a character).
// After the last chunk the text is released.
func (m *Manager) ReadChunk(loadID string) (Chunk, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.loads[loadID]
	if !ok {
		return Chunk{}, errors.New("unknown or finished load")
	}
	end := l.offset + ChunkSize
	if end >= len(l.text) {
		end = len(l.text)
	} else {
		for end > l.offset && !utf8.RuneStart(l.text[end]) {
			end--
		}
	}
	chunk := Chunk{Text: l.text[l.offset:end]}
	l.offset = end
	if l.offset >= len(l.text) {
		chunk.Done = true
		delete(m.loads, loadID)
	}
	return chunk, nil
}

// BeginSave starts collecting the text of a save.
func (m *Manager) BeginSave() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.newID()
	m.saves[id] = &strings.Builder{}
	return id
}

// AppendSave adds the next piece of text to a save.
func (m *Manager) AppendSave(saveID, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.saves[saveID]
	if !ok {
		return errors.New("unknown save")
	}
	b.WriteString(text)
	return nil
}

// Discard drops an unfinished load or save.
func (m *Manager) Discard(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.loads, id)
	delete(m.saves, id)
}

// CommitSave consumes the legacy buffer and delegates to the direct path.
func (m *Manager) CommitSave(saveID string, fsys FS, path string, opts SaveOptions) (SaveResult, error) {
	m.mu.Lock()
	b, ok := m.saves[saveID]
	delete(m.saves, saveID)
	m.mu.Unlock()
	if !ok {
		return SaveResult{}, errors.New("unknown save")
	}
	return m.SaveText(fsys, path, b.String(), opts)
}

// SaveText avoids copying the native editor's complete text into a chunk
// builder. The check and write are serialized among this manager's saves;
// other processes can still change a file between the check and replacement.
func (m *Manager) SaveText(fsys FS, path, text string, opts SaveOptions) (SaveResult, error) {
	if opts.Encoding != "" && !ValidEncoding(opts.Encoding) {
		return SaveResult{}, fmt.Errorf("unsupported encoding %q", opts.Encoding)
	}
	data, err := Encode(text, opts.Encoding, opts.LineEnding)
	if err != nil {
		return SaveResult{}, err
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if !opts.Force {
		cur, err := fsys.Stat(path)
		if err != nil {
			return SaveResult{}, err
		}
		existed := opts.ExpectedExists || opts.ExpectedModTime != 0 || opts.ExpectedDigest != ""
		conflict := SaveResult{Conflict: true, Size: cur.Size, ModTime: cur.ModTime}
		if cur.Exists != existed || cur.IsDir || (existed && (cur.ModTime != opts.ExpectedModTime || cur.Size != opts.ExpectedSize)) {
			return conflict, nil
		}
		if existed && opts.ExpectedDigest != "" {
			raw, err := fsys.ReadFile(path)
			if err != nil {
				return SaveResult{}, err
			}
			if digest(raw) != opts.ExpectedDigest {
				return conflict, nil
			}
		}
	}
	if err := fsys.WriteFile(path, data); err != nil {
		return SaveResult{}, err
	}
	info, err := fsys.Stat(path)
	if err != nil {
		return SaveResult{}, err
	}
	return SaveResult{Size: info.Size, ModTime: info.ModTime, Digest: digest(data)}, nil
}
