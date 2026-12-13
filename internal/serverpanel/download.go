package serverpanel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"path"
	"time"

	"github.com/shady2k/nocx/internal/transfer"
)

const downloadTicketTTL = time.Minute

type downloadBridge interface {
	Downloader() transfer.Source
}

type downloadReservation struct {
	frame  *frame
	ticket string
}

type preparedDownload struct {
	id     uint32
	ticket string
	file   *transfer.Download
	source transfer.Source
	timer  *time.Timer
	expiry time.Time
}

// Download is the pinned stream and its frame lifetime, handed to the
// coordinator only after a matching reservation and a destination choice.
type Download struct {
	File    *transfer.Download
	Source  transfer.Source
	Context context.Context
}

func (l *Launcher) openDownload(ctx context.Context, f *frame, req streamOpen) fileReply {
	reply := fileReply{Op: req.Op, ID: req.ID, Error: FailureUnsupported}
	source, ok := f.bridge.(downloadBridge)
	var args struct {
		Path string `json:"path"`
	}
	if !ok || f.module != "files" || !decodeFrame(req.Args, &args, "path") ||
		!validPanelPath(args.Path) || args.Path != path.Clean(args.Path) {
		return reply
	}
	reader := source.Downloader()
	file, err := reader.Open(args.Path)
	if err != nil {
		_, reply.Error = fileValue(nil, err)
		return reply
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if ctx.Err() != nil || !frameCanTransfer(f) {
		_ = file.Close()
		reply.Error = FailureCancelled
		return reply
	}
	if f.download != nil || l.downloadDialogs[f.owner].frame == f {
		_ = file.Close()
		reply.Error = FailureLimitExceeded
		return reply
	}
	var random [32]byte
	_, _ = rand.Read(random[:])
	item := &preparedDownload{
		id: req.ID, ticket: hex.EncodeToString(random[:]), file: file, source: reader,
		expiry: l.now().Add(downloadTicketTTL),
	}
	f.download = item
	item.timer = time.AfterFunc(downloadTicketTTL, func() { l.dropPreparedDownload(f, item.id) })
	reply.Error = ""
	reply.Value = struct {
		Ticket string `json:"ticket"`
	}{item.ticket}
	return reply
}

func frameCanTransfer(f *frame) bool {
	return f.module == "files" && f.ctx.Err() == nil && !bindingEnded(f.sessionDone, f.bridge.Done())
}

func (l *Launcher) dropPreparedDownload(f *frame, id uint32) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f.download != nil && (id == 0 || f.download.id == id) {
		_ = l.detachDownload(f).file.Close()
	}
	// A frame's teardown releases its own dialog reservation.
	if id == 0 && l.downloadDialogs[f.owner].frame == f {
		delete(l.downloadDialogs, f.owner)
	}
}

func (l *Launcher) detachDownload(f *frame) *preparedDownload {
	item := f.download
	f.download = nil
	item.timer.Stop()
	return item
}

func (l *Launcher) resolvePreparedDownload(owner uint64, session, url, ticket string, sessionDone <-chan struct{}) *frame {
	for _, f := range l.live {
		if f.url == url && f.owner == owner && f.session == session && f.sessionDone == sessionDone &&
			frameCanTransfer(f) &&
			f.download != nil && f.download.ticket == ticket && l.now().Before(f.download.expiry) {
			return f
		}
	}
	return nil
}

func (s *Source) ReserveDownload(owner uint64, session, url, ticket string, sessionDone <-chan struct{}) (string, bool) {
	l := s.launcher
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.resolvePreparedDownload(owner, session, url, ticket, sessionDone)
	if f == nil || l.downloadDialogs[owner].frame != nil {
		return "", false
	}
	if l.downloadDialogs == nil {
		l.downloadDialogs = make(map[uint64]downloadReservation)
	}
	l.downloadDialogs[owner] = downloadReservation{frame: f, ticket: ticket}
	return f.download.file.Name, true
}

func (s *Source) FinishDownload(owner uint64, session, url, ticket string, sessionDone <-chan struct{}, save bool) (*Download, bool) {
	l := s.launcher
	l.mu.Lock()
	defer l.mu.Unlock()
	reservation := l.downloadDialogs[owner]
	reserved := reservation.frame
	if reserved == nil || reserved.url != url || reserved.session != session || reservation.ticket != ticket {
		return nil, false
	}
	delete(l.downloadDialogs, owner)
	if !save {
		sessionDone = reserved.sessionDone
	}
	f := l.resolvePreparedDownload(owner, session, url, ticket, sessionDone)
	if f == nil || f != reserved {
		return nil, false
	}
	item := l.detachDownload(f)
	if !save {
		_ = item.file.Close()
		return nil, true
	}
	return &Download{File: item.file, Source: item.source, Context: f.ctx}, true
}
