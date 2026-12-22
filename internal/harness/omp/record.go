package omp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"strings"

	"github.com/shady2k/nocx/internal/harness"
)

type resumeMarker = harness.ResumeMarker

type validatedResume struct {
	marker resumeMarker
	hash   hash.Hash
	info   os.FileInfo
}

func (c *Connector) rememberValidatedResume(key string, resume *validatedResume) {
	c.resumeMu.Lock()
	defer c.resumeMu.Unlock()
	if c.validatedResumes == nil {
		c.validatedResumes = make(map[string]*validatedResume)
	}
	c.validatedResumes[key] = resume
}

func (c *Connector) takeValidatedResume(key string) *validatedResume {
	c.resumeMu.Lock()
	defer c.resumeMu.Unlock()
	resume := c.validatedResumes[key]
	delete(c.validatedResumes, key)
	return resume
}

func (c *Connector) forgetValidatedResume(key string, resume *validatedResume) {
	c.resumeMu.Lock()
	defer c.resumeMu.Unlock()
	if c.validatedResumes[key] == resume {
		delete(c.validatedResumes, key)
	}
}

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
// omp's explicit --session-dir layout is flat: only this conversation's files
// are opened, and unrelated conversation files are never traversed or read.
func checkUnrecordedNativeSession(sessionsDir, sessionUUID string) error {
	entries, err := os.ReadDir(sessionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	exact := sessionUUID + ".jsonl"
	suffix := "_" + sessionUUID + ".jsonl"
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name != exact && !strings.HasSuffix(name, suffix) {
			continue
		}
		if err := inspectUnrecordedSessionFile(filepath.Join(sessionsDir, name)); err != nil {
			return err
		}
	}
	return nil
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
