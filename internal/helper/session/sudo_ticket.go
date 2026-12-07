package session

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/sudoask"
)

const (
	sudoClaimWindow  = 30 * time.Second
	sudoAnswerWindow = 2 * time.Minute
)

var errSudoTicketUnavailable = errors.New("session: protected sudo launch is unavailable")

type sudoCarrier interface {
	Sink
	Ask(ctx context.Context, service, op string, params, result any) error
}

type hostSudoGrant struct {
	carrier    sudoCarrier
	attachment proto.AttachmentID
	ref        proto.SudoTicketRef
	ticket     *sudoask.Ticket
}

func (s *Service) openSudoTicket(ctx context.Context, ref proto.SudoTicketRef) (proto.OpenSudoTicketResult, error) {
	carrier, ok := host.ConnectionFrom(ctx).(sudoCarrier)
	attempt, tagged := strings.CutPrefix(ref.Attempt, "att-")
	_, hexErr := hex.DecodeString(attempt)
	if s.sudoBroker == nil || !ok || !tagged || len(attempt) != 16 || hexErr != nil || strings.ToLower(attempt) != attempt {
		return proto.OpenSudoTicketResult{}, errSudoTicketUnavailable
	}
	pane, err := s.find(ref.Session)
	if err != nil {
		return proto.OpenSudoTicketResult{}, err
	}
	if pane.lifecycleLaunch == nil || pane.launch.Local == nil || pane.launch.Local.PlainSSH {
		return proto.OpenSudoTicketResult{}, errSudoTicketUnavailable
	}
	return pane.openSudoTicket(ctx, s.sudoBroker, carrier, ref)
}

func (s *hostSession) openSudoTicket(ctx context.Context, broker *sudoask.Broker, carrier sudoCarrier, ref proto.SudoTicketRef) (proto.OpenSudoTicketResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return proto.OpenSudoTicketResult{}, err
	}
	if !s.ownsSudoWriterLocked(carrier, s.writerAtt) || s.sudoGrant != nil {
		return proto.OpenSudoTicketResult{}, errSudoTicketUnavailable
	}
	grant := &hostSudoGrant{carrier: carrier, attachment: s.writerAtt, ref: ref}
	presenter := &hostSudoPresenter{
		ctx: context.WithoutCancel(ctx), pane: s, grant: grant, broker: broker,
	}
	ticket, err := broker.Open(sudoask.Plan{
		Attempt: ref.Attempt, Session: s.id.Session, Responder: string(grant.attachment),
		LaunchDeadline: time.Now().Add(sudoClaimWindow),
		Presenter:      presenter, AuthorizePrompt: presenter.authorizePrompt,
	})
	if err != nil {
		return proto.OpenSudoTicketResult{}, err
	}
	grant.ticket = ticket
	s.sudoGrant = grant
	go func() {
		<-ticket.Done()
		s.mu.Lock()
		if s.sudoGrant == grant {
			s.sudoGrant = nil
		}
		s.mu.Unlock()
	}()
	return proto.OpenSudoTicketResult{AskpassPath: ticket.AskpassPath}, nil
}

func (s *Service) revokeSudoTicket(ctx context.Context, ref proto.SudoTicketRef) (proto.RevokeSudoTicketResult, error) {
	pane, err := s.find(ref.Session)
	if err != nil {
		return proto.RevokeSudoTicketResult{}, err
	}
	carrier, _ := host.ConnectionFrom(ctx).(sudoCarrier)
	pane.mu.Lock()
	defer pane.mu.Unlock()
	grant := pane.sudoGrant
	if grant == nil || grant.carrier != carrier || grant.ref != ref {
		return proto.RevokeSudoTicketResult{}, nil
	}
	grant.ticket.Close()
	pane.sudoGrant = nil
	return proto.RevokeSudoTicketResult{Revoked: true}, nil
}

func (s *hostSession) ownsSudoWriterLocked(carrier Sink, id proto.AttachmentID) bool {
	att := s.attachments[id]
	return s.writer != nil && s.writerAtt == id && att != nil && att.sink == carrier && att.subscriber == *s.writer
}

func (s *hostSession) sudoForeground(pid int) bool {
	if pid <= 0 {
		return false
	}
	group, err := s.proc.ForegroundProcessGroup()
	return err == nil && proc.InGroup(pid, group)
}

// Call with the same lock that changes the writer. Once the attachment is
// gone, no reverse answer may commit to the old grant.
func (s *hostSession) revokeDisplacedSudoLocked() {
	if grant := s.sudoGrant; grant != nil && !s.ownsSudoWriterLocked(grant.carrier, grant.attachment) {
		grant.ticket.Close()
		s.sudoGrant = nil
	}
}

type hostSudoPresenter struct {
	ctx    context.Context
	pane   *hostSession
	grant  *hostSudoGrant
	broker *sudoask.Broker

	mu      sync.Mutex
	request string
	cancel  context.CancelFunc
}

func (p *hostSudoPresenter) authorizePrompt(pid int, revoked <-chan struct{}) bool {
	if !p.ownsForeground(pid) {
		return false
	}
	ctx, cancel := context.WithTimeout(p.ctx, 2*time.Second)
	defer cancel()
	go func() {
		select {
		case <-revoked:
			cancel()
		case <-ctx.Done():
		}
	}()
	var start proto.SudoStartResult
	if err := p.grant.carrier.Ask(ctx, proto.ServiceSession, proto.OpCheckSudoStart, p.grant.ref, &start); err != nil || !start.Started {
		return false
	}
	return p.ownsForeground(pid)
}

func (p *hostSudoPresenter) ownsForeground(pid int) bool {
	p.pane.mu.Lock()
	defer p.pane.mu.Unlock()
	return p.pane.sudoGrant == p.grant && p.pane.sudoForeground(pid)
}

func (p *hostSudoPresenter) Present(prompt sudoask.Prompt) error {
	ctx, cancel := context.WithTimeout(p.ctx, sudoAnswerWindow)
	p.mu.Lock()
	p.request, p.cancel = prompt.RequestID, cancel
	p.mu.Unlock()
	go func() {
		defer cancel()
		var reply proto.SudoPasswordAnswer
		defer func() { clear(reply.Password) }()
		request := proto.SudoPasswordRequest{
			SudoTicketRef: p.grant.ref, RequestID: prompt.RequestID, Number: prompt.Number,
		}
		err := p.grant.carrier.Ask(ctx, proto.ServiceSession, proto.OpAskSudoPassword, request, &reply)
		p.pane.mu.Lock()
		defer p.pane.mu.Unlock()
		if p.pane.sudoGrant != p.grant {
			return
		}
		valid := err == nil && ctx.Err() == nil && sudoask.ValidateSecret(reply.Password) == nil
		_ = p.broker.Resolve(prompt.RequestID, prompt.Plan.Responder, valid, reply.Password)
	}()
	return nil
}

func (p *hostSudoPresenter) Close(requestID, _ string, _ sudoask.Reason) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if requestID == p.request && p.cancel != nil {
		p.cancel()
		p.request, p.cancel = "", nil
	}
}
