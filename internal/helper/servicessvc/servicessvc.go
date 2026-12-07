// Package servicessvc is the remote helper's `services` service: the units the
// host's own service manager reports (ALX-3108).
//
// It is a mapping and nothing else. Which tool runs, with which fixed
// arguments, under which bound, and how a failed pass is classified all live in
// internal/servicesprobe — the package the far helper may link — and this file
// only turns its answer into the wire. A second classification here would be
// two answers to one question, agreeing everywhere anyone looked.
//
// ONE READER PER ACCEPTED CONNECTION, like ports and git: the accept loop
// constructs a service per connection, so nothing this service learns outlives
// the client that taught it.
package servicessvc

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/portsprobe"
	"github.com/shady2k/nocx/internal/servicesprobe"
)

// Service is the helper's `services` service.
type Service struct {
	runner portsprobe.Runner
}

// New builds the services service over the runner that executes the listing.
// A nil runner is a service with no way to answer, which is a programming error
// rather than a mode — the composition root passes the deployed runner.
func New(runner portsprobe.Runner) *Service {
	return &Service{runner: runner}
}

// Name is the reserved service name the host registers it under.
func (s *Service) Name() string { return proto.ServiceServices }

// Ops is the closed set of operations this service serves: one listing, and no
// arguments to it.
func (s *Service) Ops() []string { return []string{proto.OpServicesList} }

// ParamsSchema declares each op's params type; the host decodes a request's
// params through it and audits it for argv at registration (D3). The listing's
// params are empty, which is the audit's easiest case: there is nothing here
// that could name a command.
func (s *Service) ParamsSchema(op string) *host.Schema {
	if op == proto.OpServicesList {
		return host.SchemaFor(proto.ServicesListParams{})
	}
	return nil
}

// Call dispatches one named operation. The listing runs under the request's
// context, so a caller that gives up stops the host's tool rather than leaving
// it running for nobody.
func (s *Service) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	if op != proto.OpServicesList {
		return nil, fmt.Errorf("servicessvc: no op %q", op)
	}
	if err := ctx.Err(); err != nil {
		// A withdrawn request has no listing to report.
		return nil, err
	}
	var params proto.ServicesListParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, fmt.Errorf("servicessvc: unreadable params: %w", err)
		}
	}
	return servicesprobe.List(ctx, s.runner, params.Format), nil
}
