package omp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/shady2k/nocx/internal/harness"
)

type resumeMarker = harness.ResumeMarker

func validateResumeMarker(m resumeMarker) (hash.Hash, os.FileInfo, error) {
	return harness.ValidateResumePrefix(m)
}

func (c *codec) checkpoint() error {
	marker, updated, err := c.tracker.Checkpoint(c.markerPath, c.sessionFile)
	if err != nil {
		return err
	}
	if updated {
		c.expected = marker
		c.validated = true
	}
	return nil
}

// checkUnrecordedNativeSession rejects starting omp when a native session file
// for sessionUUID already holds messages or corruption without a resume marker.
func checkUnrecordedNativeSession(sessionsDir, sessionUUID string) error {
	if _, err := os.Stat(sessionsDir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	exact := sessionUUID + ".jsonl"
	suffix := "_" + sessionUUID + ".jsonl"
	return filepath.WalkDir(sessionsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		name := entry.Name()
		if name != exact && !strings.HasSuffix(name, suffix) {
			return nil
		}
		return inspectUnrecordedSessionFile(path)
	})
}

func inspectUnrecordedSessionFile(path string) error {
	file, err := os.Open(path) //nolint:gosec // connector-owned sessions directory
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return fmt.Errorf("persisted history has no resume record: %w", err)
		}
		if entry.Type == "message" {
			return errors.New("persisted history has no resume record")
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("persisted history has no resume record: %w", err)
	}
	return nil
}
