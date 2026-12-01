package app

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/peerpin"
	"github.com/shady2k/nocx/internal/storage"
)

const helperUpdateJournal = "helper-update-cleanup"

type helperUpdateClose struct {
	Generation string       `json:"generation"`
	Pane       string       `json:"pane"`
	Instance   string       `json:"instance,omitempty"`
	Process    peerpin.Root `json:"process,omitzero"`
	Ended      bool         `json:"ended,omitempty"`
}

// retireLegacyHelperSessions runs before ordinary recovery. Protocol 25 used
// an account-wide socket and can hold sessions from several application
// profiles. A verified peer may close only the sessions this profile recorded.
func retireLegacyHelperSessions(
	ctx context.Context, home string, rec content.SessionReconciler,
	store storage.DocumentStore,
) map[string]string {
	if rec == nil || store == nil || proto.LegacyUpdateVersion == proto.Version {
		return nil
	}
	rows, err := rec.Pending(ctx)
	if err != nil {
		log.From(ctx).Warn("could not read sessions for helper upgrade cleanup", "error", err)
		return nil
	}
	journal := make(map[string]helperUpdateClose)
	_, journalErr := store.Read(helperUpdateJournal, &journal)
	if journalErr != nil {
		log.From(ctx).Warn("could not read helper upgrade cleanup journal", "error", journalErr)
	}
	if journal == nil || journalErr != nil {
		journal = make(map[string]helperUpdateClose)
	}

	save := func(sid string, next helperUpdateClose) bool {
		previous, existed := journal[sid]
		journal[sid] = next
		if err := store.Write(helperUpdateJournal, journal); err != nil {
			if existed {
				journal[sid] = previous
			} else {
				delete(journal, sid)
			}
			log.From(ctx).Warn("could not save helper upgrade cleanup journal", "session", sid, "error", err)
			return false
		}
		return true
	}

	type group struct {
		path string
		rows []content.PendingSession
	}
	groups := make(map[string]*group)
	recovery := make(map[string]string)
	for _, row := range rows {
		if !isLocalBinding(row) || row.PaneID == "" || !validHelperSessionID(row.SessionID) {
			continue
		}
		id := row.SessionID
		previous, recorded := journal[id]
		if recorded && (previous.Generation != row.Generation || previous.Pane != row.PaneID) {
			continue
		}
		if recorded && previous.Ended {
			continue
		}
		path, err := endpoint.LegacyUpdatePath(endpoint.Dir(home), proto.GenerationID(row.Generation))
		if err != nil {
			continue
		}
		socket, err := os.Lstat(path)
		present := err == nil && socket.Mode()&os.ModeSocket != 0
		if !present && !recorded {
			continue
		}
		g := groups[row.Generation]
		if g == nil {
			g = &group{path: path}
			groups[row.Generation] = g
		}
		g.rows = append(g.rows, row)
	}

	cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if journalErr == nil {
		for generation, g := range groups {
			err := closeLegacyHelperGroup(cleanupCtx, g.path, generation, g.rows, journal, save)
			if err != nil {
				log.From(ctx).Warn("could not reach a legacy helper during upgrade cleanup", "generation", generation, "error", err)
			}
		}
	}
	for sid, record := range journal {
		if !record.Ended {
			continue
		}
		recovery[record.Pane] = "ended"
		err := rec.Apply(ctx, content.SessionJudgement{SessionID: sid, Verdict: content.VerdictAbsent})
		if err != nil && !errors.Is(err, content.ErrNotPending) {
			log.From(ctx).Warn("could not reconcile a session closed during helper upgrade", "session", sid, "error", err)
		}
	}
	for _, g := range groups {
		for _, row := range g.rows {
			if !journal[row.SessionID].Ended {
				recovery[row.PaneID] = "pending"
			}
		}
	}
	return recovery
}

func closeLegacyHelperGroup(
	ctx context.Context, path, generation string, rows []content.PendingSession,
	journal map[string]helperUpdateClose, save func(string, helperUpdateClose) bool,
) error {
	c, err := dialLegacyHelper(ctx, path, generation)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			for _, row := range rows {
				record := journal[row.SessionID]
				if confirmedHelperExit(record.Process) {
					record.Ended = true
					save(row.SessionID, record)
				}
			}
		}
		return err
	}
	defer func() { _ = c.Close() }()

	pid, instance := c.Identity()
	process, err := (peerpin.SystemPinner{}).Pin(pid)
	if err != nil {
		return fmt.Errorf("pin legacy helper instance: %w", err)
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		sid := row.SessionID
		previous := journal[sid]
		priorRequest := sameHelperProcess(previous.Process, process) && previous.Instance == instance
		if !priorRequest && confirmedHelperExit(previous.Process) {
			previous.Ended = true
			save(sid, previous)
			continue
		}
		record := helperUpdateClose{Generation: generation, Pane: row.PaneID, Instance: instance, Process: process}
		if !priorRequest && !save(sid, record) {
			continue
		}
		err := c.CloseSession(ctx, sid)
		var refusal *helperclient.RefusalError
		switch {
		case err == nil, priorRequest && errors.As(err, &refusal) && refusal.Code == proto.ErrCodeNoSuchSession:
			record.Ended = true
			save(sid, record)
		default:
			if errors.As(err, &refusal) {
				// A definite refusal carries no unresolved close request.
				record.Instance = ""
				record.Process = peerpin.Root{}
				save(sid, record)
			}
			log.From(ctx).Warn("legacy helper did not confirm closing a session", "session", sid, "error", err)
		}
	}
	return nil
}

func dialLegacyHelper(ctx context.Context, path, generation string) (*helperclient.LegacyUpdateCloser, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("legacy helper endpoint did not return a Unix socket")
	}
	deadline, _ := ctx.Deadline()
	if deadlineErr := socket.SetDeadline(deadline); deadlineErr != nil {
		_ = conn.Close()
		return nil, deadlineErr
	}
	closer, err := helperclient.DialLegacyUpdateCloser(ctx, socket, generation)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return closer, nil
}

func sameHelperProcess(a, b peerpin.Root) bool {
	return a.PID == b.PID && a.StartTime.Equal(b.StartTime)
}

func confirmedHelperExit(previous peerpin.Root) bool {
	if previous.PID <= 0 || previous.StartTime.IsZero() {
		return false
	}
	if current, err := (peerpin.SystemPinner{}).Pin(previous.PID); err == nil {
		return !sameHelperProcess(current, previous)
	}
	process, err := os.FindProcess(previous.PID)
	if errors.Is(err, os.ErrProcessDone) {
		return true
	}
	if err != nil {
		return false
	}
	defer func() { _ = process.Release() }()
	return errors.Is(process.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

func validHelperSessionID(id string) bool {
	if len(id) != 32 {
		return false
	}
	var raw [16]byte
	_, err := hex.Decode(raw[:], []byte(id))
	return err == nil && id == hex.EncodeToString(raw[:])
}
