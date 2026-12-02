package app

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/peerpin"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/transport"
)

const helperUpdateJournal = "helper-update-cleanup"

type helperUpdateClose struct {
	Generation string       `json:"generation"`
	Pane       string       `json:"pane"`
	Process    peerpin.Root `json:"process,omitzero"`
	Since      time.Time    `json:"since,omitzero"`
	ClosedAt   time.Time    `json:"closedAt,omitzero"` // Set only from a successful close-session reply.
}

type helperUpdateCleanup struct {
	home  string
	rec   content.SessionReconciler
	store storage.DocumentStore

	mu       sync.Mutex
	recovery map[string]transport.HelperUpdateRecovery
}

// update serializes startup, explicit retries and acknowledgments. A read of
// sessions.live alone never contacts an old helper.
func (c *helperUpdateCleanup) update(ctx context.Context, retryPane, acknowledgedSession string) map[string]transport.HelperUpdateRecovery {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rec == nil || c.store == nil {
		return nil
	}
	switch {
	case c.recovery == nil:
		c.recovery = make(map[string]transport.HelperUpdateRecovery)
		c.run(ctx, "")
	case retryPane != "" && c.recovery[retryPane].Status == "pending":
		c.run(ctx, retryPane)
	case acknowledgedSession != "":
		c.acknowledge(ctx, acknowledgedSession)
	}
	return maps.Clone(c.recovery)
}

func (c *helperUpdateCleanup) readJournal(ctx context.Context) (map[string]helperUpdateClose, error) {
	journal := make(map[string]helperUpdateClose)
	_, err := c.store.Read(helperUpdateJournal, &journal)
	if err != nil {
		log.From(ctx).Warn("could not read helper upgrade cleanup journal", "error", err)
	}
	if journal == nil || err != nil {
		journal = make(map[string]helperUpdateClose)
	}
	return journal, err
}

func (c *helperUpdateCleanup) writeJournal(ctx context.Context, journal map[string]helperUpdateClose) bool {
	if err := c.store.Write(helperUpdateJournal, journal); err != nil {
		log.From(ctx).Warn("could not save helper upgrade cleanup journal", "error", err)
		return false
	}
	return true
}

func (c *helperUpdateCleanup) acknowledge(ctx context.Context, sid string) {
	journal, err := c.readJournal(ctx)
	record, found := journal[sid]
	if err != nil || !found || record.ClosedAt.IsZero() || c.recovery[record.Pane].SessionID != sid ||
		c.recovery[record.Pane].Status != "ended" {
		return
	}
	// A receipt hidden by a newer receipt for the same pane must not return
	// after the visible one was delivered.
	for id, entry := range journal {
		if entry.Pane == record.Pane && !entry.ClosedAt.IsZero() && !sessionFollows(entry.Since, id, record.Since, sid) {
			delete(journal, id)
		}
	}
	if c.writeJournal(ctx, journal) {
		delete(c.recovery, record.Pane)
	}
}

type helperUpdateGroup struct {
	rows    []content.PendingSession
	closer  *helperclient.LegacyUpdateCloser
	process peerpin.Root
}

// run is called with the recovery lock held. The intent batch goes to disk
// before any close, and the outcome batch after the last reply. A saved
// intention cannot prove the close ran. Even a later absence or process exit
// only establishes that the old shell is gone, not what ended it.
func (c *helperUpdateCleanup) run(ctx context.Context, pane string) {
	rows, err := c.rec.Pending(ctx)
	if err != nil {
		log.From(ctx).Warn("could not read sessions for helper upgrade cleanup", "error", err)
		return
	}
	journal, journalErr := c.readJournal(ctx)
	next := maps.Clone(journal)
	latest := make(map[string]content.PendingSession)
	pending := make(map[string]content.PendingSession)
	for _, row := range rows {
		if row.PaneID != "" && !isSpawnClaim(row) {
			latest[row.PaneID] = row // Pending is ordered oldest first.
			pending[row.SessionID] = row
		}
	}
	previous := c.recovery[pane]
	if previous.Status == "pending" && journalErr == nil {
		if replacement := latest[pane]; replacement.SessionID != "" && replacement.SessionID != previous.SessionID {
			delete(c.recovery, pane)
		} else if record, known := journal[previous.SessionID]; known && pending[previous.SessionID].SessionID == "" {
			// The ordinary reconciliation pass may have expired the binding.
			// The exact local identity already saved for this retry is still
			// the only shell the cleanup is allowed to look up.
			row := content.PendingSession{
				SessionID: previous.SessionID, Generation: record.Generation, PaneID: record.Pane, Since: record.Since,
			}
			rows = append(rows, row)
			pending[row.SessionID], latest[row.PaneID] = row, row
		}
	}
	for sid, record := range journal {
		if pane != "" && record.Pane != pane {
			continue
		}
		row, found := pending[sid]
		newer := latest[record.Pane]
		replaced := newer.SessionID != "" && sessionFollows(newer.Since, newer.SessionID, record.Since, sid)
		switch {
		case found && (row.Generation != record.Generation || row.PaneID != record.Pane):
			delete(next, sid)
		case !record.ClosedAt.IsZero() && (replaced || time.Since(record.ClosedAt) >= content.DefaultUnreconciledRetention):
			if !found || c.reconcileAbsent(ctx, sid) {
				delete(next, sid)
			}
		case record.ClosedAt.IsZero() && !found:
			delete(next, sid)
		}
	}

	dir := endpoint.Dir(c.home)
	sockets := legacyHelperSockets(dir)
	groups := make(map[string]*helperUpdateGroup)
	for _, row := range rows {
		if pane != "" && row.PaneID != pane || !isLocalBinding(row) ||
			row.PaneID == "" || !validHelperSessionID(row.SessionID) {
			continue
		}
		sid := row.SessionID
		record, recorded := next[sid]
		if !record.ClosedAt.IsZero() || !recorded && previous.SessionID != sid && len(sockets[generationSocketSuffix(dir, row.Generation)]) == 0 {
			continue
		}
		if latest[row.PaneID].SessionID == sid {
			c.recovery[row.PaneID] = transport.HelperUpdateRecovery{SessionID: sid, Status: "pending"}
		}
		g := groups[row.Generation]
		if g == nil {
			g = &helperUpdateGroup{}
			groups[row.Generation] = g
		}
		g.rows = append(g.rows, row)
	}
	if journalErr != nil {
		return
	}

	cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for generation, group := range groups {
		group.closer, group.process = openLegacyHelper(cleanupCtx, dir, generation, sockets[generationSocketSuffix(dir, generation)])
		if group.closer != nil {
			defer func() { _ = group.closer.Close() }()
		}
		for _, row := range group.rows {
			sid := row.SessionID
			record, exists := next[sid]
			if !exists {
				record = helperUpdateClose{Generation: generation, Pane: row.PaneID, Since: row.Since}
			}
			if record.Process.PID == 0 {
				record.Process = group.process
			}
			next[sid] = record
		}
	}
	if !maps.Equal(next, journal) && !c.writeJournal(ctx, next) {
		return
	}

	outcomes := maps.Clone(next)
	for _, group := range groups {
		for _, row := range group.rows {
			c.closeSession(ctx, cleanupCtx, row.SessionID, group, outcomes)
		}
	}
	if !maps.Equal(outcomes, next) && !c.writeJournal(ctx, outcomes) {
		outcomes = next
	}
	c.publishOutcomes(ctx, pane, latest, outcomes)
	for sid, record := range next {
		if _, kept := outcomes[sid]; !kept && c.recovery[record.Pane].SessionID == sid {
			delete(c.recovery, record.Pane)
		}
	}
}

func (c *helperUpdateCleanup) publishOutcomes(
	ctx context.Context, pane string, latest map[string]content.PendingSession, outcomes map[string]helperUpdateClose,
) {
	// Two saved sessions can share a pane across incarnations. Reconcile each
	// exact ID, but never display the older session's reason over a replacement.
	for sid, record := range outcomes {
		if record.ClosedAt.IsZero() || pane != "" && record.Pane != pane {
			continue
		}
		status := "ended"
		if !c.reconcileAbsent(ctx, sid) {
			status = "pending"
		}
		newer := latest[record.Pane]
		if newer.SessionID != "" && sessionFollows(newer.Since, newer.SessionID, record.Since, sid) {
			continue
		}
		selectedID := c.recovery[record.Pane].SessionID
		if selected := outcomes[selectedID]; !selected.ClosedAt.IsZero() && sessionFollows(selected.Since, selectedID, record.Since, sid) {
			continue
		}
		c.recovery[record.Pane] = transport.HelperUpdateRecovery{SessionID: sid, Status: status}
	}
}

func sessionFollows(since time.Time, sid string, previousSince time.Time, previousID string) bool {
	return since.After(previousSince) || since.Equal(previousSince) && sid > previousID
}

func (c *helperUpdateCleanup) closeSession(ctx, cleanupCtx context.Context, sid string, group *helperUpdateGroup, journal map[string]helperUpdateClose) {
	record := journal[sid]
	if record.Process.PID != 0 && !sameHelperProcess(record.Process, group.process) {
		if confirmedHelperExit(record.Process) && c.reconcileAbsent(ctx, sid) {
			delete(journal, sid)
		}
		return
	}
	if group.closer == nil || cleanupCtx.Err() != nil {
		return
	}
	err := group.closer.CloseSession(cleanupCtx, sid)
	var refusal *helperclient.RefusalError
	switch {
	case err == nil:
		record.ClosedAt = time.Now()
		journal[sid] = record
	case errors.As(err, &refusal) && refusal.Code == proto.ErrCodeNoSuchSession:
		if c.reconcileAbsent(ctx, sid) {
			delete(journal, sid)
		}
	default:
		log.From(ctx).Warn("legacy helper did not confirm closing a session", "session", sid, "error", err)
	}
}

func (c *helperUpdateCleanup) reconcileAbsent(ctx context.Context, sid string) bool {
	if err := c.rec.Apply(ctx, content.SessionJudgement{SessionID: sid, Verdict: content.VerdictAbsent}); err != nil && !errors.Is(err, content.ErrNotPending) {
		log.From(ctx).Warn("could not reconcile a session gone during helper upgrade", "session", sid, "error", err)
		return false
	}
	return true
}

// Match the endpoint's canonical suffix, but never trust that prefix as the
// helper identity. The close client authenticates the full hash.
func generationSocketSuffix(dir, generation string) string {
	path, err := endpoint.LegacyUpdatePath(dir, proto.GenerationID(generation), strconv.Itoa(proto.FirstLegacyUpdateVersion))
	if err != nil {
		return ""
	}
	_, suffix, _ := strings.Cut(filepath.Base(path), "-")
	return suffix
}

func legacyHelperSockets(dir string) map[string][]string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	sockets := make(map[string][]string)
	for _, entry := range entries {
		version, suffix, _ := strings.Cut(entry.Name(), "-")
		if proto.IsLegacyUpdateVersion(version) && entry.Type()&os.ModeSocket != 0 {
			sockets[suffix] = append(sockets[suffix], version)
		}
	}
	return sockets
}

func openLegacyHelper(ctx context.Context, dir, generation string, versions []string) (*helperclient.LegacyUpdateCloser, peerpin.Root) {
	for _, version := range versions {
		path, err := endpoint.LegacyUpdatePath(dir, proto.GenerationID(generation), version)
		if err != nil {
			break
		}
		closer, err := dialLegacyHelper(ctx, path, version, generation)
		if err == nil {
			process, pinErr := (peerpin.SystemPinner{}).Pin(closer.PID())
			if pinErr == nil {
				return closer, process
			}
			_ = closer.Close()
			err = pinErr
		}
		log.From(ctx).Warn("could not reach a legacy helper during upgrade cleanup", "generation", generation, "protocol", version, "error", err)
	}
	return nil, peerpin.Root{}
}

func dialLegacyHelper(ctx context.Context, path, version, generation string) (*helperclient.LegacyUpdateCloser, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("legacy helper endpoint %q did not return a Unix socket", path)
	}
	deadline, _ := ctx.Deadline()
	if deadlineErr := socket.SetDeadline(deadline); deadlineErr != nil {
		_ = conn.Close()
		return nil, deadlineErr
	}
	closer, err := helperclient.DialLegacyUpdateCloser(ctx, socket, version, generation)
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
