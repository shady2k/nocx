// Package assistanttest provides fixtures for assistant integration tests.
package assistanttest

import (
	"path/filepath"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log/logtest"
)

// OpenLedger opens a disposable ledger with the production implementation.
func OpenLedger(t *testing.T) content.LedgerRepository {
	t.Helper()
	_, logger := logtest.New(t)
	db, err := content.Open(t.Context(), content.Config{
		Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db.Ledger()
}
