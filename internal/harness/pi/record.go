package pi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/shady2k/nocx/internal/harness"
)

type resumeMarker = harness.ResumeMarker

// validate permits an append after a crash, but never a replacement or rollback
// of the prefix already acknowledged by nocx.
func validateResumeMarker(m resumeMarker) error {
	_, _, err := harness.ValidateResumePrefix(m)
	return err
}

func (c *codec) checkpoint() error {
	if c.markerPath == "" || c.sessionFile == "" {
		return nil
	}
	raw, err := os.ReadFile(c.sessionFile) //nolint:gosec // pi's native session path from its RPC state
	if errors.Is(err, os.ErrNotExist) && c.expected.SessionFile == "" {
		return nil
	}
	if err != nil {
		return err
	}
	// pi does not persist a new session until it has messages to resume.
	hasMessages := false
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var entry struct {
			Type string `json:"type"`
		}
		if err = json.Unmarshal(line, &entry); err != nil {
			return err
		}
		if entry.Type == "message" {
			hasMessages = true
		}
	}
	if !hasMessages {
		return nil
	}
	marker := resumeMarker{SessionFile: c.sessionFile, Bytes: int64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
	if err := harness.WriteResumeRecord(c.markerPath, marker); err != nil {
		return err
	}
	c.expected = marker
	return nil
}

// prepareResumeRecord delegates to harness.PrepareResumeRecord so existing
// crash-before-rename tests exercise the shared atomic writer.
func prepareResumeRecord(path string, raw []byte) (string, error) {
	return harness.PrepareResumeRecord(path, raw)
}
