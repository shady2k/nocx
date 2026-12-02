package pi

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

// newTestConnector uses the production constructor without a tool endpoint.
func newTestConnector(t testing.TB, dataDir string, env []string) *Connector {
	t.Helper()
	c := NewWithBase(dataDir, env, harness.Base{})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}
