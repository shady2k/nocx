package harness

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

// cataloguePassTimeout bounds shared work independently of any one caller.
const cataloguePassTimeout = 30 * time.Second

// AgentCatalogue is the connector's readiness and, when ready, its models.
type AgentCatalogue struct {
	ID           string
	Readiness    Readiness
	Models       []Model
	ToolBoundary ToolBoundary
}

// CatalogueService caches connector facts until somebody asks again.
//
// It does not expire on a timer and it does not watch the agent's files: the
// surfaces that can see a person's change — Settings and the model popover —
// ask with refresh, and a pass in flight is joined rather than started twice.
// That is one catalogue per refresh, never one agent run per model.
type CatalogueService struct {
	mu         sync.Mutex
	connectors map[string]Harness
	cached     []AgentCatalogue
	flight     *cataloguePass
}

type cataloguePass struct {
	refresh bool
	done    chan struct{}
	rows    []AgentCatalogue
	err     error
}

// NewCatalogue takes a snapshot of the connectors wired at the composition root.
func NewCatalogue(connectors map[string]Harness) *CatalogueService {
	return &CatalogueService{connectors: maps.Clone(connectors)}
}

// Catalogue returns one shared pass. A cancelled waiter leaves the bounded pass
// running for other callers; a failed pass never replaces the last good cache.
//
// A pass already in flight IS the refresh: it started after the last answer, so
// a caller asking for one joins it instead of starting a second run of the same
// connectors. A pass that was started to fill an empty cache is joined too —
// it reads the same fresh state a refresh would.
func (c *CatalogueService) Catalogue(ctx context.Context, refresh bool) ([]AgentCatalogue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	pass := c.flight
	if pass == nil && c.cached != nil && !refresh {
		rows := cloneCatalogue(c.cached)
		c.mu.Unlock()
		return rows, nil
	}
	if pass == nil {
		pass = &cataloguePass{done: make(chan struct{}), refresh: refresh}
		c.flight = pass
		go c.completePass(context.WithoutCancel(ctx), pass)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pass.done:
		return cloneCatalogue(pass.rows), pass.err
	}
}

func (c *CatalogueService) completePass(ctx context.Context, pass *cataloguePass) {
	ctx, cancel := context.WithTimeout(ctx, cataloguePassTimeout)
	defer cancel()
	rows, err := c.catalogue(ctx, pass.refresh)
	c.mu.Lock()
	defer c.mu.Unlock()
	pass.rows, pass.err = rows, err
	if c.flight == pass {
		// A row that is not ready is still an ANSWER, and its models are still
		// what this agent offers: hiding a non-empty catalogue because the
		// default model failed is what left a person with no way to choose a
		// working one (ALX-2605). The cache holds the answer; a caller who needs
		// a newer one asks for one.
		if err == nil {
			c.cached = rows
		}
		c.flight = nil
	}
	close(pass.done)
}

func (c *CatalogueService) catalogue(ctx context.Context, refresh bool) ([]AgentCatalogue, error) {
	rows := make([]AgentCatalogue, 0, len(c.connectors))
	for _, id := range slices.Sorted(maps.Keys(c.connectors)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		connector := c.connectors[id]
		if refresh {
			if invalidator, ok := connector.(interface{ InvalidateCatalogue() }); ok {
				invalidator.InvalidateCatalogue()
			}
		}
		row := AgentCatalogue{ID: id, ToolBoundary: connector.Facts().ToolBoundary}
		// A connector that can read readiness and models together is asked
		// ONCE: two questions about one state are two runs of the agent, and the
		// second one's failure is not a different answer, it is the same answer
		// arriving twice (ALX-2623).
		if snapshotter, ok := connector.(Snapshotter); ok {
			snapshot := snapshotter.Snapshot(ctx)
			row.Readiness = snapshot.Readiness
			row.Models = slices.Clone(snapshot.Models)
			rows = append(rows, row)
			continue
		}
		row.Readiness = connector.Readiness(ctx)
		// The models are asked for independently of the readiness verdict: an
		// agent whose default model is not configured can still offer the
		// models that are, and those are the ones a person can choose.
		if cataloguer, ok := connector.(Cataloguer); ok && row.Readiness.State != NotInstalled {
			models, err := cataloguer.Models(ctx)
			if err != nil {
				return nil, fmt.Errorf("harness catalogue %s: models: %w", id, err)
			}
			row.Models = slices.Clone(models)
		}
		rows = append(rows, row)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func cloneCatalogue(rows []AgentCatalogue) []AgentCatalogue {
	cloned := slices.Clone(rows)
	for i := range cloned {
		cloned[i].Models = slices.Clone(rows[i].Models)
	}
	return cloned
}
