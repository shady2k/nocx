package claude

import (
	"bufio"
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
	"strings"

	"github.com/google/uuid"

	"github.com/shady2k/nocx/internal/harness"
)

type validatedResume struct {
	marker harness.ResumeMarker
	hash   hash.Hash
	info   os.FileInfo
}

type launchMeta struct {
	SessionID      string `json:"sessionId"`
	ConfigDir      string `json:"configDir"`
	HasTools       bool   `json:"hasTools"`
	Model          string `json:"model,omitempty"`
	RequestedModel string `json:"requestedModel,omitempty"`
}

type launchRecord struct {
	meta         launchMeta
	prevalidated *validatedResume
}

func (c *Connector) rememberLaunch(dir string, record launchRecord) {
	c.launchMu.Lock()
	defer c.launchMu.Unlock()
	if c.launches == nil {
		c.launches = make(map[string]launchRecord)
	}
	c.launches[dir] = record
}

func (c *Connector) takeLaunch(dir string) (launchRecord, bool) {
	c.launchMu.Lock()
	defer c.launchMu.Unlock()
	record, ok := c.launches[dir]
	delete(c.launches, dir)
	return record, ok
}

func (c *Connector) forgetLaunch(dir string, record launchRecord) {
	c.launchMu.Lock()
	defer c.launchMu.Unlock()
	if current, ok := c.launches[dir]; ok && current.meta.SessionID == record.meta.SessionID {
		delete(c.launches, dir)
	}
}

// conversationSessionID maps a nocx ConversationID deterministically to the
// lowercase UUID format Claude Code requires for --session-id and --resume.
func conversationSessionID(conversationID string) string {
	return strings.ToLower(uuid.NewSHA1(claudeSessionNamespace, []byte(conversationID)).String())
}

var claudeSessionNamespace = uuid.MustParse("1d6f86e0-8f0a-4f5f-9e05-35f1f0e9a6b1")

func claudeConfigDir(env []string) string {
	var configDir, home string
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || value == "" {
			continue
		}
		switch key {
		case "CLAUDE_CONFIG_DIR":
			configDir = value
		case "HOME":
			home = value
		}
	}
	if configDir != "" {
		return configDir
	}
	if home != "" {
		return filepath.Join(home, ".claude")
	}
	return ""
}

// Claude transcripts live under projects/<encoded-cwd>/<session-uuid>.jsonl.
// A session UUID is unique within one config directory, so only this
// conversation's files are considered.
func nativeSessionFiles(configDir, sessionUUID string) ([]string, error) {
	projects := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projects)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(projects, entry.Name(), sessionUUID+".jsonl")
		info, statErr := os.Stat(path) //nolint:gosec // connector-owned native transcript path
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return nil, statErr
		}
		if info.Mode().IsRegular() {
			matches = append(matches, path)
		}
	}
	return matches, nil
}

func unrecordedNativeSession(configDir, sessionUUID string) ([]string, error) {
	matches, err := nativeSessionFiles(configDir, sessionUUID)
	if err != nil {
		return nil, err
	}
	var harmless []string
	for _, path := range matches {
		meaningful, inspectErr := inspectNativeFile(path)
		if inspectErr != nil {
			return nil, fmt.Errorf("persisted history has no resume record: %w", inspectErr)
		}
		if meaningful {
			return nil, errors.New("persisted history has no resume record")
		}
		harmless = append(harmless, path)
	}
	return harmless, nil
}

func inspectNativeFile(path string) (bool, error) {
	file, err := os.Open(path) //nolint:gosec // connector-owned native session path
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReader(file)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var entry struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(trimmed, &entry); err != nil {
				return false, err
			}
			if isConversationEntry(entry.Type) {
				return true, nil
			}
		}
		if errors.Is(readErr, io.EOF) {
			return false, nil
		}
		if readErr != nil {
			return false, readErr
		}
	}
}

func isConversationEntry(entryType string) bool {
	return entryType == "user" || entryType == "assistant"
}

// nativeResumeTracker checkpoints complete JSONL lines of Claude's native
// transcript. Claude does not emit the shared tracker's type:"message" marker,
// so progress is measured by user/assistant entries while preserving the same
// prefix SHA-256 guarantee.
type nativeResumeTracker struct {
	sessionFile string
	offset      int64
	hasMessages bool
	hash        hash.Hash
	stat        os.FileInfo
	persisted   harness.ResumeMarker
	readBytes   int64
	writes      int
}

func (t *nativeResumeTracker) Seed(marker harness.ResumeMarker, h hash.Hash, info os.FileInfo) {
	t.sessionFile = marker.SessionFile
	t.offset = marker.Bytes
	t.hasMessages = true
	t.hash = h
	t.stat = info
	t.persisted = marker
}

func (t *nativeResumeTracker) Checkpoint(markerPath, sessionFile string) (harness.ResumeMarker, bool, error) {
	if markerPath == "" || sessionFile == "" {
		return t.persisted, false, nil
	}
	info, err := os.Stat(sessionFile) //nolint:gosec // connector-owned native session path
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
	file, err := os.Open(sessionFile) //nolint:gosec // connector-owned native session path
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
	// Claude appends JSONL lines. Never checkpoint a partial trailing line:
	// the next checkpoint reads it again together with its remaining bytes.
	lineEnd := bytes.LastIndexByte(delta, '\n')
	if lineEnd < 0 {
		return t.persisted, false, nil
	}
	complete := delta[:lineEnd+1]
	deltaHasMessages := false
	for _, line := range bytes.Split(complete, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var entry struct {
			Type string `json:"type"`
		}
		if err = json.Unmarshal(line, &entry); err != nil {
			return t.persisted, false, err
		}
		if isConversationEntry(entry.Type) {
			deltaHasMessages = true
		}
	}
	baseHash := t.hash
	if baseHash == nil {
		baseHash = sha256.New()
	}
	nextHash, err := cloneSHA256(baseHash)
	if err != nil {
		return t.persisted, false, err
	}
	_, _ = nextHash.Write(complete)
	nextOffset := t.offset + int64(len(complete))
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
	marker := harness.ResumeMarker{SessionFile: sessionFile, Bytes: nextOffset, SHA256: digest}
	if err := harness.WriteResumeRecord(markerPath, marker); err != nil {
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

// ReadBytes reports how many bytes the tracker has read from the native
// transcript, including a trailing partial line that was not checkpointed.
func (t *nativeResumeTracker) ReadBytes() int64 { return t.readBytes }

// Writes reports how many resume markers the tracker persisted.
func (t *nativeResumeTracker) Writes() int { return t.writes }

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
