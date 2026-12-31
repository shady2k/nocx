package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
)

// ResumeMarker checkpoints the persisted prefix of a connector's native JSONL
// session file so a truncated, rolled-back, or replaced session fails as lost.
type ResumeMarker struct {
	SessionFile string `json:"sessionFile"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
}

// ValidateResumePrefix verifies the exact recorded prefix [0, Bytes) of a
// native session file and returns the positioned SHA-256 hasher plus stat info
// so incremental checkpointing can continue from Bytes without re-reading.
func ValidateResumePrefix(m ResumeMarker) (hash.Hash, os.FileInfo, error) {
	if m.Bytes <= 0 || m.SHA256 == "" {
		return nil, nil, errors.New("invalid native session checkpoint")
	}
	file, err := os.Open(m.SessionFile) //nolint:gosec // connector-owned native session path from RPC state
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	h := sha256.New()
	if _, err := io.CopyN(h, file, m.Bytes); err != nil {
		return nil, nil, err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != m.SHA256 {
		return nil, nil, errors.New("native session checkpoint differs")
	}
	return h, info, nil
}

// PrepareResumeRecord writes and fsyncs a private sibling file, leaving any
// existing resume record untouched until the caller renames it into place.
func PrepareResumeRecord(path string, raw []byte) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".resume-*.json")
	if err != nil {
		return "", err
	}
	name := file.Name()
	_, writeErr := file.Write(raw)
	syncErr := file.Sync()
	if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// WriteResumeRecord atomically persists marker to path.
func WriteResumeRecord(path string, marker ResumeMarker) error {
	encoded, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	temp, err := PrepareResumeRecord(path, encoded)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp) }()
	return os.Rename(temp, path)
}

// ResumeTracker incrementally hashes and scans only newly appended JSONL bytes
// across turns and terminal frames, avoiding O(N^2) re-reads and redundant
// fsync+rename writes on unchanged session files.
type ResumeTracker struct {
	sessionFile string
	offset      int64
	hasMessages bool
	hash        hash.Hash
	stat        os.FileInfo
	persisted   ResumeMarker
	readBytes   int64
	writes      int
}

// Seed initializes the tracker at an already validated prefix so subsequent
// checkpoints read only bytes appended after marker.Bytes.
func (t *ResumeTracker) Seed(marker ResumeMarker, h hash.Hash, info os.FileInfo) {
	t.sessionFile = marker.SessionFile
	t.offset = marker.Bytes
	t.hasMessages = true
	t.hash = h
	t.stat = info
	t.persisted = marker
}

// ReadBytes returns total bytes read from the session file by Checkpoint calls.
func (t *ResumeTracker) ReadBytes() int64 { return t.readBytes }

// Writes returns total atomic resume-record writes committed by Checkpoint.
func (t *ResumeTracker) Writes() int { return t.writes }

// Checkpoint advances the checkpoint over newly appended bytes in sessionFile.
// It returns (persisted, false, nil) without reading or writing when the file
// is unchanged since the last checkpoint.
func (t *ResumeTracker) Checkpoint(markerPath, sessionFile string) (ResumeMarker, bool, error) {
	if markerPath == "" || sessionFile == "" {
		return t.persisted, false, nil
	}
	info, err := os.Stat(sessionFile) //nolint:gosec // connector-owned native session path from RPC state
	if errors.Is(err, os.ErrNotExist) && t.persisted.SessionFile == "" {
		return t.persisted, false, nil
	}
	if err != nil {
		return t.persisted, false, err
	}
	if t.hash != nil && t.sessionFile == sessionFile && t.stat != nil &&
		os.SameFile(t.stat, info) && info.Size() == t.offset && info.ModTime().Equal(t.stat.ModTime()) {
		return t.persisted, false, nil
	}
	if t.hash != nil && (t.sessionFile != sessionFile || t.stat == nil || !os.SameFile(t.stat, info) || info.Size() < t.offset) {
		return t.persisted, false, errors.New("native session file was replaced or truncated")
	}
	file, err := os.Open(sessionFile) //nolint:gosec // connector-owned native session path from RPC state
	if err != nil {
		return t.persisted, false, err
	}
	defer func() { _ = file.Close() }()
	openInfo, err := file.Stat()
	if err != nil {
		return t.persisted, false, err
	}
	if t.hash != nil && (!os.SameFile(t.stat, openInfo) || openInfo.Size() < t.offset) {
		return t.persisted, false, errors.New("native session file was replaced or truncated")
	}
	if t.offset > 0 {
		if _, seekErr := file.Seek(t.offset, io.SeekStart); seekErr != nil {
			return t.persisted, false, seekErr
		}
	}
	delta, err := io.ReadAll(file)
	if err != nil {
		return t.persisted, false, err
	}
	t.readBytes += int64(len(delta))
	if len(delta) == 0 {
		t.stat = openInfo
		return t.persisted, false, nil
	}
	// Work on a cloned hasher so a malformed appended line leaves the
	// committed prefix state untouched.
	baseHash := t.hash
	if baseHash == nil {
		baseHash = sha256.New()
	}
	nextHash, err := cloneSHA256(baseHash)
	if err != nil {
		return t.persisted, false, err
	}
	deltaHasMessages := false
	for _, line := range bytes.Split(bytes.TrimSpace(delta), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var entry struct {
			Type string `json:"type"`
		}
		if err = json.Unmarshal(line, &entry); err != nil {
			return t.persisted, false, err
		}
		if entry.Type == "message" {
			deltaHasMessages = true
		}
	}
	_, _ = nextHash.Write(delta)
	nextOffset := t.offset + int64(len(delta))
	digest := fmt.Sprintf("%x", nextHash.Sum(nil))
	nextHasMessages := t.hasMessages || deltaHasMessages
	if !nextHasMessages {
		t.sessionFile = sessionFile
		t.hash = nextHash
		t.offset = nextOffset
		t.stat = openInfo
		return t.persisted, false, nil
	}
	if t.persisted.SessionFile == sessionFile && t.persisted.Bytes == nextOffset && t.persisted.SHA256 == digest {
		t.sessionFile = sessionFile
		t.hash = nextHash
		t.offset = nextOffset
		t.stat = openInfo
		t.hasMessages = true
		return t.persisted, false, nil
	}
	marker := ResumeMarker{SessionFile: sessionFile, Bytes: nextOffset, SHA256: digest}
	if err := WriteResumeRecord(markerPath, marker); err != nil {
		return t.persisted, false, err
	}
	t.sessionFile = sessionFile
	t.hash = nextHash
	t.offset = nextOffset
	t.stat = openInfo
	t.hasMessages = true
	t.persisted = marker
	t.writes++
	return marker, true, nil
}

func cloneSHA256(src hash.Hash) (hash.Hash, error) {
	marshaler, ok := src.(encoding.BinaryMarshaler)
	if !ok {
		return nil, errors.New("sha256 hasher does not support state marshaling")
	}
	state, err := marshaler.MarshalBinary()
	if err != nil {
		return nil, err
	}
	dst := sha256.New()
	unmarshaler, ok := dst.(encoding.BinaryUnmarshaler)
	if !ok {
		return nil, errors.New("sha256 hasher does not support state unmarshaling")
	}
	if err := unmarshaler.UnmarshalBinary(state); err != nil {
		return nil, err
	}
	return dst, nil
}
