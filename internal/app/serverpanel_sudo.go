package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/transport"
)

type panelSudoIssuer func(context.Context, assistant.EffectBinding, string, string) (transport.RemoteSudoCallbacks, func(), error)

type panelSudoRelayGrant struct {
	peer      panelHelperClient
	ctx       context.Context
	digest    string
	callbacks transport.RemoteSudoCallbacks
}

func (r *remoteSudoRelay) addPanel(ref proto.PanelSudoRef, grant *panelSudoRelayGrant) func() {
	r.mu.Lock()
	if r.panel == nil {
		r.panel = make(map[proto.PanelSudoRef]*panelSudoRelayGrant)
	}
	r.panel[ref] = grant
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.panel, ref)
		r.mu.Unlock()
	}
}

func (r *remoteSudoRelay) lookupPanel(ctx context.Context, terminal *proto.SudoTicketRef, invocation proto.PanelSudoInvocation) *panelSudoRelayGrant {
	peer := client.ReverseClient(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	grant := r.panel[invocation.PanelSudoRef]
	if terminal != nil || peer == nil || grant == nil || grant.peer != peer ||
		grant.ctx.Err() != nil || ctx.Err() != nil || grant.digest != invocation.Digest {
		return nil
	}
	return grant
}

func (p panelEffects) openPanelSudoGrant(ctx context.Context, peer panelHelperClient, command, digest string) (*proto.PanelSudoRef, func(), error) {
	if p.sudoIssuer == nil || p.sudoRelay == nil {
		return nil, nil, serverpanel.FailureDenied
	}
	ref := proto.PanelSudoRef{OperationID: panelSudoID(), Attempt: proto.PanelSudoAttemptPrefix + panelSudoID()}
	callbacks, revoke, err := p.sudoIssuer(ctx, p.binding, ref.Attempt, command)
	if err != nil {
		return nil, nil, serverpanel.FailureDenied
	}
	remove := p.sudoRelay.addPanel(ref, &panelSudoRelayGrant{peer: peer, ctx: ctx, digest: digest, callbacks: callbacks})
	return &ref, func() {
		remove()
		revoke()
	}, nil
}

func (p panelEffects) rootStream(ctx context.Context, peer panelHelperClient, request serverpanel.StreamRequest,
	run func(context.Context, proto.PanelStreamParams) serverpanel.Failure,
) serverpanel.Failure {
	if p.sudoIssuer == nil || p.sudoRelay == nil || p.executor == nil {
		return serverpanel.FailureDenied
	}
	params := proto.PanelStreamParams{StreamID: panelSudoID(), Kind: request.Kind, Source: request.Source, Target: request.Target}
	argv := proto.PanelLogsArgv(params)
	if argv == nil {
		return serverpanel.FailureUnsupported
	}
	rootArgv := proto.PanelSudoArgv(argv)
	command := shellintegration.QuoteAgentArgv(rootArgv)
	args, err := panelCommandArguments("", rootArgv, nil)
	if err != nil {
		return serverpanel.FailureFailed
	}
	operation := p.request(request.RequestID, "session.run", args)
	operation.ProtectedSudoArgv = argv
	_, err = p.executor.Execute(ctx, operation, func(runCtx context.Context) (json.RawMessage, error) {
		ref, closeGrant, grantErr := p.openPanelSudoGrant(runCtx, peer, command, proto.DigestPanelSudo(params, rootArgv))
		if grantErr != nil {
			return nil, grantErr
		}
		defer closeGrant()
		params.Sudo = ref
		switch failure := run(runCtx, params); failure {
		case "":
			return nil, nil
		case serverpanel.FailureCancelled, serverpanel.FailureDisconnected:
			return nil, errors.Join(failure, context.Canceled)
		default:
			return nil, failure
		}
	})
	var failure serverpanel.Failure
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, assistant.ErrEffectDenied), errors.Is(err, assistant.ErrEffectConflict):
		p.reportDenial(ctx, "stream.open", request.RequestID, err)
		return serverpanel.FailureDenied
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return serverpanel.FailureCancelled
	case err != nil:
		return serverpanel.FailureFailed
	default:
		return ""
	}
}

func panelSudoID() string { return strings.ReplaceAll(uuid.NewString(), "-", "") }
