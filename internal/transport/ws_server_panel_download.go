package transport

import (
	"context"
	"encoding/json"
	"io"

	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/session"
)

type panelDownloadSource interface {
	ReserveDownload(owner uint64, session, url, ticket string, sessionDone <-chan struct{}) (string, bool)
	FinishDownload(owner uint64, session, url, ticket string, sessionDone <-chan struct{}, save bool) (*serverpanel.Download, bool)
}

type panelDownloadParams struct {
	Action    string `json:"action"`
	SessionID string `json:"sessionId"`
	URL       string `json:"url"`
	Ticket    string `json:"ticket"`
}

type panelDownloadResult struct {
	Name       string `json:"name"`
	Ticket     string `json:"ticket"`
	TransferID string `json:"transferId"`
}

func validatePanelDownloadParams(raw json.RawMessage) string {
	var params panelDownloadParams
	if why := decodeParamsStrict(raw, &params); why != "" {
		return why
	}
	switch params.Action {
	case "reserve", "save", "drop":
	default:
		return "invalid params: expected a panel download action"
	}
	if len(params.SessionID) == 0 || len(params.SessionID) > serverPanelSessionIDMaxLen ||
		len(params.URL) == 0 || len(params.URL) > 128 || !isLowerHex(params.Ticket, uploadTicketHexLen) {
		return "invalid params: expected the live frame and its prepared download ticket"
	}
	return ""
}

func (s *WSServer) handlePanelDownload(w *wsConn, r Responder, req jsonrpcRequest) {
	var p panelDownloadParams
	if json.Unmarshal(req.Params, &p) != nil {
		return
	}
	refuse := func() {
		_ = r.TryError(req.ID, RPCError{Code: -32602, Message: "The panel download is unavailable"})
	}
	source, ok := s.serverPanelSource.(panelDownloadSource)
	if !ok || w == nil {
		refuse()
		return
	}
	var sessionDone <-chan struct{}
	if p.Action != "drop" {
		target, reason := s.panelTargetFor(w, p.SessionID)
		if reason != "" || target.SessionDone == nil {
			refuse()
			return
		}
		sessionDone = target.SessionDone
	}
	if p.Action == "reserve" {
		name, reserved := source.ReserveDownload(w.id, p.SessionID, p.URL, p.Ticket, sessionDone)
		if !reserved {
			refuse()
			return
		}
		_ = r.TryResult(req.ID, mustMarshal(panelDownloadResult{Name: name}))
		return
	}
	download, consumed := source.FinishDownload(w.id, p.SessionID, p.URL, p.Ticket, sessionDone, p.Action == "save")
	if !consumed {
		refuse()
		return
	}
	if download == nil {
		_ = r.TryResult(req.ID, mustMarshal(panelDownloadResult{}))
		return
	}
	id, err := newTransferID()
	if err != nil {
		_ = download.File.Close()
		refuse()
		return
	}
	ctx, cancel := context.WithCancel(download.Context)
	rt := &runningTransfer{
		id: id, dir: dirDownload, sessionID: session.ID(p.SessionID),
		download: download.File, nativeSave: true, panelDownload: true,
		ctx: ctx, cancel: cancel, dest: make(chan io.Writer, 1), done: make(chan struct{}),
	}
	if err := s.startDownload(rt, download.Source); err != nil {
		cancel()
		_ = download.File.Close()
		refuse()
		return
	}
	_ = r.TryResult(req.ID, mustMarshal(panelDownloadResult{
		Name: download.File.Name, TransferID: id, Ticket: rt.ticket,
	}))
}
