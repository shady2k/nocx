package app

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/transport"
)

var errHostedSudoUnavailable = errors.New("the hosted sudo ticket is unavailable")

type remoteSudoRelay struct {
	mu    sync.Mutex
	grant *remoteSudoRelayGrant
	panel map[proto.PanelSudoRef]*panelSudoRelayGrant
}

type remoteSudoRelayGrant struct {
	ref       proto.SudoTicketRef
	callbacks transport.RemoteSudoCallbacks
}

func (r *remoteSudoRelay) lookup(ref *proto.SudoTicketRef) *remoteSudoRelayGrant {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ref == nil || r.grant == nil || r.grant.ref != *ref {
		return nil
	}
	return r.grant
}

func (r *remoteSudoRelay) handlers() *client.ReverseRegistry {
	registry := client.NewReverseRegistry()
	r.registerHandlers(registry)
	return registry
}

func (r *remoteSudoRelay) registerHandlers(registry *client.ReverseRegistry) {
	registry.Register(proto.ServiceSession, proto.OpCheckSudoStart, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req proto.SudoCheckStartRequest
		if err := decodeReverseParams(raw, &req); err != nil {
			return nil, err
		}
		if req.Panel != nil {
			grant := r.lookupPanel(ctx, req.SudoTicketRef, *req.Panel)
			return proto.SudoStartResult{Started: grant != nil && grant.callbacks.CheckStart(ctx)}, nil
		}
		grant := r.lookup(req.SudoTicketRef)
		return proto.SudoStartResult{Started: grant != nil && grant.callbacks.CheckStart(ctx)}, nil
	})
	registry.Register(proto.ServiceSession, proto.OpAskSudoPassword, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req proto.SudoPasswordRequest
		if err := decodeReverseParams(raw, &req); err != nil {
			return nil, err
		}
		if req.Panel != nil {
			grant := r.lookupPanel(ctx, req.SudoTicketRef, *req.Panel)
			if grant == nil {
				return nil, errHostedSudoUnavailable
			}
			password, err := grant.callbacks.Ask(ctx, req.RequestID, req.Number)
			return &proto.SudoPasswordAnswer{Password: password}, err
		}
		grant := r.lookup(req.SudoTicketRef)
		if grant == nil {
			return nil, errHostedSudoUnavailable
		}
		password, err := grant.callbacks.Ask(ctx, req.RequestID, req.Number)
		return &proto.SudoPasswordAnswer{Password: password}, err
	})
}

func (r *helperRegistry) HasRemoteSudo(sid session.ID) bool {
	h, ok := r.hostFor(sid)
	return ok && h.f.fp != ""
}

// The carrier for inventory may have reconnected since the pane last attached.
// The helper accepts tickets only on the current writer's connection.
func (h *hostedShellCarrier) sudoClientLocked() *client.Client {
	if h.dead || h.closing || h.sudoRelay == nil || h.client == nil || h.client != h.attachedClient {
		return nil
	}
	select {
	case <-h.client.Done():
		return nil
	default:
		return h.client
	}
}

func (r *helperRegistry) OpenRemoteSudo(ctx context.Context, sid session.ID, attempt lifecycle.AttemptID, callbacks transport.RemoteSudoCallbacks) (transport.RemoteSudoTicket, error) {
	h, ok := r.hostFor(sid)
	if !ok || h.f.fp == "" {
		return transport.RemoteSudoTicket{}, errHostedSudoUnavailable
	}
	h.mu.Lock()
	c, relay := h.sudoClientLocked(), h.sudoRelay
	h.mu.Unlock()
	// The endpoint the live lane dialed travels with the connection that rides
	// it: a saved sudo password is bound to an address, never to the alias the
	// shell was opened by.
	var endpointHost string
	endpointPort := 0
	if endpoint := h.endpoint.Load(); endpoint != nil {
		endpointHost, endpointPort = endpoint.Host, endpoint.Port
	}
	if c == nil {
		return transport.RemoteSudoTicket{}, errHostedSudoUnavailable
	}
	grant := &remoteSudoRelayGrant{
		ref: proto.SudoTicketRef{
			Session: proto.HostSessionID{Generation: proto.GenerationID(h.f.install.generation), Session: string(sid)},
			Attempt: string(attempt),
		},
		callbacks: callbacks,
	}
	relay.mu.Lock()
	if relay.grant != nil {
		relay.mu.Unlock()
		return transport.RemoteSudoTicket{}, errHostedSudoUnavailable
	}
	relay.grant = grant
	relay.mu.Unlock()

	revoke := func() {
		relay.mu.Lock()
		if relay.grant != grant {
			relay.mu.Unlock()
			return
		}
		// Keep the slot reserved until the helper observes the revocation.
		// A reverse request during this interval is refused by transport.
		relay.mu.Unlock()
		cleanup, cancel := unacceptedSessionRollback(ctx)
		defer cancel()
		var result proto.RevokeSudoTicketResult
		_ = c.Call(cleanup, proto.ServiceSession, proto.OpRevokeSudoTicket, grant.ref, &result)
		relay.mu.Lock()
		if relay.grant == grant {
			relay.grant = nil
		}
		relay.mu.Unlock()
	}

	openCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var result proto.OpenSudoTicketResult
	if err := c.Call(openCtx, proto.ServiceSession, proto.OpOpenSudoTicket, grant.ref, &result); err != nil {
		go revoke()
		return transport.RemoteSudoTicket{}, err
	}
	return transport.RemoteSudoTicket{
		Path: result.AskpassPath, Host: h.f.host, EndpointHost: endpointHost,
		EndpointPort: endpointPort, Done: c.Done(), Revoke: revoke,
	}, nil
}
