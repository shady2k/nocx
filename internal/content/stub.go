package content

import (
	"context"
	"time"

	"github.com/shady2k/nocx/internal/log"
)

// Stub is the no-op implementation of ContentDB. Every repository method logs
// the call and returns ErrNotImplemented. It exists so the seam compiles and
// can be injected before the SQLite implementation lands.
type Stub struct {
	log log.Logger
}

// NewStub creates a Stub that logs calls through logger.
func NewStub(logger log.Logger) *Stub {
	return &Stub{log: logger}
}

// convStub implements ConversationRepository for the stub.
type convStub struct {
	log log.Logger
}

func (s *convStub) Save(_ context.Context, conv Conversation) error {
	s.log.Info("content stub: ConversationRepository.Save", "id", conv.ID)
	return ErrNotImplemented
}

func (s *convStub) GetByID(_ context.Context, id string) (*Conversation, error) {
	s.log.Info("content stub: ConversationRepository.GetByID", "id", id)
	return nil, ErrNotImplemented
}

func (s *convStub) List(_ context.Context, limit int) ([]Conversation, error) {
	s.log.Info("content stub: ConversationRepository.List", "limit", limit)
	return nil, ErrNotImplemented
}

// Conversations returns a stub ConversationRepository.
func (s *Stub) Conversations() ConversationRepository {
	s.log.Info("content stub: Conversations called (no-op)")
	return &convStub{log: s.log}
}

// Ledger returns a stub LedgerRepository.
func (s *Stub) Ledger() LedgerRepository {
	s.log.Info("content stub: Ledger called (no-op)")
	return &ledgerStub{log: s.log}
}

// Layout returns a stub LayoutRepository.
func (s *Stub) Layout() LayoutRepository {
	s.log.Info("content stub: Layout called (no-op)")
	return &layoutStub{log: s.log}
}

// APIRuns returns a stub API-run repository.
func (s *Stub) APIRuns() APIRunRepository {
	s.log.Info("content stub: APIRuns called (no-op)")
	return &apiRunStub{log: s.log}
}

// SessionOutput returns a stub recorder. It is what the terminal runs with
// when the content key could not be read: history.status already says the
// store is not running, and the stance below says the consequence a detached
// session will meet.
func (s *Stub) SessionOutput() SessionOutputRepository {
	s.log.Info("content stub: SessionOutput called (no-op)")
	return &sessionOutputStub{log: s.log}
}

// Reconcile returns a reconciler with nothing to reconcile. It is not a
// refusal: a store that never opened inherited no sessions, so an empty
// pending set is the honest answer and every verdict is about a session it
// never carried over.
func (s *Stub) Reconcile() SessionReconciler {
	s.log.Info("content stub: Reconcile called (no-op)")
	return &reconcileStub{log: s.log}
}

type reconcileStub struct {
	log log.Logger
}

func (s *reconcileStub) Pending(_ context.Context) ([]PendingSession, error) {
	return nil, nil
}

func (s *reconcileStub) Apply(_ context.Context, j SessionJudgement) error {
	s.log.Info("content stub: SessionReconciler.Apply", "session_id", j.SessionID, "verdict", string(j.Verdict))
	return ErrNotPending
}

func (s *reconcileStub) SweepStale(_ context.Context, _ time.Duration) (int, error) {
	return 0, nil
}

func (s *reconcileStub) DropSpawnClaim(_ context.Context, id string) error {
	s.log.Info("content stub: SessionReconciler.DropSpawnClaim", "claim", id)
	return nil
}

type sessionOutputStub struct {
	log log.Logger
}

// Append keeps nothing and says so. It is NOT an error: the caller reads
// Kept and leaves its persistence cursor where it is, which is what puts the
// ring back under client acks alone — the degrade the product states rather
// than a failure it retries.
func (s *sessionOutputStub) Append(_ context.Context, in SessionOutputAppend) (SessionOutputResult, error) {
	s.log.Info("content stub: SessionOutputRepository.Append",
		"session_id", in.SessionID, "offset", in.Offset, "bytes", len(in.Body))
	return SessionOutputResult{}, nil
}

// Skip keeps nothing and says so, for the same reason Append does: with no
// store there is no recording, so there is nothing for a hole to be a hole
// in. The caller reads Kept and leaves its cursor where it is.
func (s *sessionOutputStub) Skip(_ context.Context, sessionID string, resumeAt uint64, reason string) (SessionOutputResult, error) {
	s.log.Info("content stub: SessionOutputRepository.Skip",
		"session_id", sessionID, "resume_at", resumeAt, "reason", reason)
	return SessionOutputResult{}, nil
}

func (s *sessionOutputStub) RecoveryStatus(_ context.Context, sessionID string) (SessionOutputRecoveryStatus, error) {
	s.log.Info("content stub: SessionOutputRepository.RecoveryStatus", "session_id", sessionID)
	return SessionOutputRecoveryStatus{Gaps: []Gap{}}, nil
}

func (s *sessionOutputStub) Read(_ context.Context, sessionID string) (SessionOutputRecording, error) {
	s.log.Info("content stub: SessionOutputRepository.Read", "session_id", sessionID)
	return SessionOutputRecording{SessionID: sessionID}, nil
}

// Stance is historyOff rather than a fourth member: with no store there is no
// history at all, which is the sentence the two switches already produce, and
// a stub-only reason would be a vocabulary the product has to learn for a
// state it already describes through history.status.available.
func (s *sessionOutputStub) Stance() SessionOutputStance {
	return SessionOutputHistoryOff
}

type apiRunStub struct {
	log log.Logger
}

func (s *apiRunStub) Begin(_ context.Context, start APIRunStart) (APIRun, error) {
	s.log.Info("content stub: APIRunRepository.Begin", "collection", start.CollectionPath, "request", start.RequestRelPath)
	return APIRun{}, ErrNotImplemented
}

func (s *apiRunStub) Complete(_ context.Context, id int64, _ APIRunResult) (APIRun, error) {
	s.log.Info("content stub: APIRunRepository.Complete", "id", id)
	return APIRun{}, ErrNotImplemented
}

func (s *apiRunStub) Get(_ context.Context, id int64) (APIRun, error) {
	s.log.Info("content stub: APIRunRepository.Get", "id", id)
	return APIRun{}, ErrNotImplemented
}

func (s *apiRunStub) List(_ context.Context, collectionPath, requestRelPath string) ([]APIRun, error) {
	s.log.Info("content stub: APIRunRepository.List", "collection", collectionPath, "request", requestRelPath)
	return nil, ErrNotImplemented
}

func (s *apiRunStub) Delete(_ context.Context, id int64) error {
	s.log.Info("content stub: APIRunRepository.Delete", "id", id)
	return ErrNotImplemented
}

var _ APIRunRepository = (*apiRunStub)(nil)

// workerCheckoutStub implements WorkerCheckoutRepository for the stub.
type workerCheckoutStub struct {
	log log.Logger
}

var _ WorkerCheckoutRepository = (*workerCheckoutStub)(nil)

// Put answers ErrNotImplemented: a store that is not there records nothing,
// and the spawn that asked keeps its checkout either way.
func (s *workerCheckoutStub) Put(_ context.Context, co WorkerCheckout) error {
	s.log.Info("content stub: WorkerCheckoutRepository.Put", "path", co.Path)
	return ErrNotImplemented
}

// Touch is a no-op that says so, not an error: a pane opened in a directory
// nobody recorded changes no row, which is the same answer the real store
// gives for a path it does not carry.
func (s *workerCheckoutStub) Touch(_ context.Context, path string, _ int64) error {
	s.log.Info("content stub: WorkerCheckoutRepository.Touch", "path", path)
	return nil
}

// List and All answer empty with a nil error: with no store there are no
// rows, and "no annotation" is a true answer the reader joins against git's
// own list either way.
func (s *workerCheckoutStub) List(_ context.Context, repoKey string) ([]WorkerCheckout, error) {
	s.log.Info("content stub: WorkerCheckoutRepository.List", "repo_key", repoKey)
	return nil, nil
}

func (s *workerCheckoutStub) All(_ context.Context) ([]WorkerCheckout, error) {
	s.log.Info("content stub: WorkerCheckoutRepository.All")
	return nil, nil
}

// Delete is idempotent and silent: there is nothing to drop and nothing
// dropped.
func (s *workerCheckoutStub) Delete(_ context.Context, _ string, _ []string) error {
	return nil
}

// WorkerCheckouts returns a stub worker-checkout repository. With no store
// there are no rows, and a caller that asks is told the reads found nothing
// rather than handed an error to interpret: the reader joins against git's
// own list either way, and a missing annotation is not a missing checkout.
func (s *Stub) WorkerCheckouts() WorkerCheckoutRepository {
	return &workerCheckoutStub{log: s.log}
}

// Backup returns ErrNotImplemented: the stub has nothing to snapshot.
func (s *Stub) Backup(_ context.Context, destPath string) error {
	s.log.Info("content stub: Backup called (no-op)", "dest", destPath)
	return ErrNotImplemented
}

// Close is a no-op.
func (s *Stub) Close() error {
	s.log.Info("content stub: Close called (no-op)")
	return nil
}

var _ LedgerRepository = (*ledgerStub)(nil)

// ledgerStub implements LedgerRepository for the stub.
func (s *ledgerStub) PinConversationModel(context.Context, string, string, string) error {
	return ErrNotImplemented
}

func (s *ledgerStub) ConversationModel(context.Context, string, string) (string, error) {
	return "", ErrNotImplemented
}

type ledgerStub struct {
	log log.Logger
}

func (s *ledgerStub) CreateSession(_ context.Context, sess Session) error {
	s.log.Info("content stub: LedgerRepository.CreateSession", "id", sess.ID)
	return ErrNotImplemented
}

func (s *ledgerStub) BindSpawnedSession(_ context.Context, sess Session, claim string) error {
	s.log.Info("content stub: LedgerRepository.BindSpawnedSession", "id", sess.ID, "claim", claim)
	return ErrNotImplemented
}

func (s *ledgerStub) SwapSessionPane(_ context.Context, paneID, fromID, toID string) error {
	s.log.Info("content stub: LedgerRepository.SwapSessionPane", "pane", paneID, "from", fromID, "to", toID)
	return ErrNotImplemented
}

func (s *ledgerStub) ApplyLifecycleFrame(ctx context.Context, sessionID string, offset uint64, apply func(ctx context.Context) error) error {
	s.log.Info("content stub: LedgerRepository.ApplyLifecycleFrame", "id", sessionID, "offset", offset)
	// The frame is the kernel's as well as the store's: it is applied, and
	// with no store there is nothing to record and nothing that can fail.
	return apply(ctx)
}

func (s *ledgerStub) SessionRoute(_ context.Context, sessionID string) (*SessionRoute, bool, error) {
	s.log.Info("content stub: LedgerRepository.SessionRoute", "id", sessionID)
	return nil, false, nil
}

func (s *ledgerStub) LifecycleCursor(ctx context.Context, sessionID string) (uint64, bool, error) {
	s.log.Info("content stub: LedgerRepository.LifecycleCursor", "id", sessionID)
	return 0, false, nil
}

func (s *ledgerStub) LifecycleReconciled(ctx context.Context, sessionID string) error {
	s.log.Info("content stub: LedgerRepository.LifecycleReconciled", "id", sessionID)
	return nil
}

func (s *ledgerStub) DeleteSession(_ context.Context, id string) error {
	s.log.Info("content stub: LedgerRepository.DeleteSession", "id", id)
	return ErrNotImplemented
}

func (s *ledgerStub) EnsureEnvironment(_ context.Context, env Environment) error {
	s.log.Info("content stub: LedgerRepository.EnsureEnvironment", "id", env.ID)
	return ErrNotImplemented
}

func (s *ledgerStub) RecordObservation(_ context.Context, obs Observation) (int64, error) {
	s.log.Info("content stub: LedgerRepository.RecordObservation", "environment", obs.EnvironmentID)
	return 0, ErrNotImplemented
}

func (s *ledgerStub) RecordCompleted(_ context.Context, in CompletedCommand) (string, error) {
	s.log.Info("content stub: LedgerRepository.RecordCompleted", "intent", in.Intent)
	return "", ErrNotImplemented
}

func (s *ledgerStub) Submit(_ context.Context, in SubmitEntry) (SubmitResult, error) {
	s.log.Info("content stub: LedgerRepository.Submit", "id", in.ID, "intent", in.Intent)
	return SubmitResult{}, ErrNotImplemented
}

func (s *ledgerStub) Entry(_ context.Context, id string) (*LedgerEntry, error) {
	s.log.Info("content stub: LedgerRepository.Entry", "id", id)
	return nil, ErrNotImplemented
}

func (s *ledgerStub) ListEntries(_ context.Context, limit int) ([]LedgerEntrySummary, error) {
	s.log.Info("content stub: LedgerRepository.ListEntries", "limit", limit)
	return nil, ErrNotImplemented
}

func (s *ledgerStub) QueryEntries(_ context.Context, q LedgerQuery) (LedgerPage, error) {
	s.log.Info("content stub: LedgerRepository.QueryEntries", "scope", q.Scope, "limit", q.Limit)
	return LedgerPage{Entries: []LedgerEntrySummary{}}, ErrNotImplemented
}

func (s *ledgerStub) RewriteRedaction(_ context.Context, entryID string, span Redaction, reference string) error {
	s.log.Info("content stub: LedgerRepository.RewriteRedaction", "entry", entryID, "span", span, "reference", reference)
	return ErrNotImplemented
}

func (s *ledgerStub) DeleteEntry(_ context.Context, id string) error {
	s.log.Info("content stub: LedgerRepository.DeleteEntry", "id", id)
	return ErrNotImplemented
}

func (s *ledgerStub) EvictEntries(_ context.Context, req EvictionRequest) (EvictionResult, error) {
	s.log.Info("content stub: LedgerRepository.EvictEntries", "before", req.Before, "max", req.Max)
	return EvictionResult{}, ErrNotImplemented
}

func (s *ledgerStub) EvictBodies(_ context.Context, req BodyEvictionRequest) (BodyEvictionResult, error) {
	s.log.Info("content stub: LedgerRepository.EvictBodies", "keep", req.KeepBytes, "max", req.Max)
	return BodyEvictionResult{}, ErrNotImplemented
}

func (s *ledgerStub) Watermark(_ context.Context) (RetentionWatermark, error) {
	s.log.Info("content stub: LedgerRepository.Watermark")
	return RetentionWatermark{}, ErrNotImplemented
}

func (s *ledgerStub) EntryForShellAttempt(_ context.Context, paneID, shellAttempt string) (string, error) {
	s.log.Info("content stub: LedgerRepository.EntryForShellAttempt", "pane", paneID, "shellAttempt", shellAttempt)
	return "", nil
}

func (s *ledgerStub) StartExecution(_ context.Context, in StartExecution) (int64, error) {
	s.log.Info("content stub: LedgerRepository.StartExecution", "entry", in.EntryID)
	return 0, ErrNotImplemented
}

func (s *ledgerStub) FinishExecution(_ context.Context, executionID int64, end FinishExecution) error {
	s.log.Info("content stub: LedgerRepository.FinishExecution", "execution", executionID)
	return ErrNotImplemented
}

func (s *ledgerStub) AbandonUnstarted(_ context.Context, _ string, _ int64) error {
	return ErrNotImplemented
}

func (s *ledgerStub) AppendArtifact(_ context.Context, in AppendArtifact) (string, error) {
	s.log.Info("content stub: LedgerRepository.AppendArtifact", "id", in.ID)
	return "", ErrNotImplemented
}

func (s *ledgerStub) CaptureOutput(_ context.Context, in CaptureOutput) (bool, error) {
	s.log.Info("content stub: LedgerRepository.CaptureOutput",
		"artifact", in.ArtifactID, "seq", in.Seq, "bytes", len(in.Body))
	return false, nil
}

func (s *ledgerStub) OpenBlockOutput(_ context.Context, in OpenBlockOutput) (string, error) {
	s.log.Info("content stub: LedgerRepository.OpenBlockOutput",
		"entry", in.EntryID, "artifact", in.ArtifactID)
	return "", ErrNotImplemented
}

func (s *ledgerStub) AppendBlockRows(_ context.Context, in AppendBlockRows) error {
	s.log.Info("content stub: LedgerRepository.AppendBlockRows",
		"entry", in.EntryID, "artifact", in.ArtifactID, "rows", len(in.Rows))
	return ErrNotImplemented
}

func (s *ledgerStub) CloseBlockRows(_ context.Context, in CloseBlockRows) (BlockRowsSummary, error) {
	s.log.Info("content stub: LedgerRepository.CloseBlockRows",
		"entry", in.EntryID, "artifact", in.ArtifactID)
	return BlockRowsSummary{}, ErrNotImplemented
}

func (s *ledgerStub) RecordBlockRowsFence(_ context.Context, in RecordBlockRowsFence) error {
	s.log.Info("content stub: LedgerRepository.RecordBlockRowsFence",
		"entry", in.EntryID, "artifact", in.ArtifactID)
	return ErrNotImplemented
}

func (s *ledgerStub) RecordBlockRowsOutputStart(_ context.Context, in RecordBlockRowsOutputStart) error {
	s.log.Info("content stub: LedgerRepository.RecordBlockRowsOutputStart",
		"entry", in.EntryID, "artifact", in.ArtifactID, "row", in.Row)
	return ErrNotImplemented
}

func (s *ledgerStub) OpenBlockRowsForSession(_ context.Context, sessionID string) (OpenBlockRowsEntry, error) {
	s.log.Info("content stub: LedgerRepository.OpenBlockRowsForSession", "session", sessionID)
	// No database behind the stub holds an open block, so the honest
	// answer is the zero value rather than a refusal: every fresh
	// session's first attach lands here too.
	return OpenBlockRowsEntry{}, nil
}

func (s *ledgerStub) RecordClearBoundary(_ context.Context, in RecordClearBoundary) (ClearBoundaryRecorded, error) {
	s.log.Info("content stub: LedgerRepository.RecordClearBoundary", "session", in.SessionID)
	return ClearBoundaryRecorded{}, ErrNotImplemented
}

func (s *ledgerStub) AppendChunk(_ context.Context, artifactID string, seq int, body []byte) error {
	s.log.Info("content stub: LedgerRepository.AppendChunk",
		"artifact", artifactID, "seq", seq, "bytes", len(body))
	return ErrNotImplemented
}

func (s *ledgerStub) Artifact(_ context.Context, id string) (*Artifact, error) {
	s.log.Info("content stub: LedgerRepository.Artifact", "id", id)
	return nil, ErrNotImplemented
}

func (s *ledgerStub) ArtifactRange(_ context.Context, id string, fromRow uint64, rowLimit int) (*ArtifactRange, error) {
	s.log.Info("content stub: LedgerRepository.ArtifactRange", "id", id, "fromRow", fromRow, "rowLimit", rowLimit)
	return nil, ErrNotImplemented
}

func (s *ledgerStub) AddEdge(_ context.Context, e Edge) error {
	s.log.Info("content stub: LedgerRepository.AddEdge", "from", e.From, "to", e.To, "rel", string(e.Rel))
	return ErrNotImplemented
}

func (s *ledgerStub) Edges(_ context.Context, entryID string) ([]Edge, error) {
	s.log.Info("content stub: LedgerRepository.Edges", "entry", entryID)
	return nil, ErrNotImplemented
}

func (s *ledgerStub) AddCause(_ context.Context, turnID, causedID string) (int, error) {
	s.log.Info("content stub: LedgerRepository.AddCause", "turn", turnID, "caused", causedID)
	return 0, ErrNotImplemented
}

func (s *ledgerStub) Caused(_ context.Context, entryID string) ([]CausedEntry, error) {
	s.log.Info("content stub: LedgerRepository.Caused", "entry", entryID)
	return nil, ErrNotImplemented
}

func (s *ledgerStub) CaptureFrame(_ context.Context, in CaptureFrame) (CaptureFrameResult, error) {
	s.log.Info("content stub: LedgerRepository.CaptureFrame", "capture", in.CaptureID, "source", string(in.Source))
	return CaptureFrameResult{}, ErrNotImplemented
}

func (s *ledgerStub) OpenProse(_ context.Context, turnID string, runID int64) (ProseBlock, error) {
	s.log.Info("content stub: LedgerRepository.OpenProse", "turn", turnID, "run", runID)
	return ProseBlock{}, ErrNotImplemented
}

func (s *ledgerStub) SealProse(_ context.Context, entryID string) error {
	s.log.Info("content stub: LedgerRepository.SealProse", "entry", entryID)
	return ErrNotImplemented
}

func (s *ledgerStub) SteerTarget(_ context.Context, runID int64) (SteerTarget, error) {
	s.log.Info("content stub: LedgerRepository.SteerTarget", "run", runID)
	return SteerTarget{}, ErrNotImplemented
}

func (s *ledgerStub) SubmitSteer(_ context.Context, turnID string, runID int64, text string) (ProseBlock, error) {
	s.log.Info("content stub: LedgerRepository.SubmitSteer", "turn", turnID, "run", runID, "chars", len(text))
	return ProseBlock{}, ErrNotImplemented
}

func (s *ledgerStub) SubmitAgentAsk(_ context.Context, in AgentAsk) (AgentAskResult, error) {
	s.log.Info("content stub: LedgerRepository.SubmitAgentAsk", "id", in.ID)
	return AgentAskResult{}, ErrNotImplemented
}

func (s *ledgerStub) RunState(_ context.Context, executionID int64) (*RunState, error) {
	s.log.Info("content stub: LedgerRepository.RunState", "execution", executionID)
	return nil, ErrNotImplemented
}

func (s *ledgerStub) TransitionRun(_ context.Context, runID int64, to RunState) error {
	s.log.Info("content stub: LedgerRepository.TransitionRun", "run", runID, "to", string(to))
	return ErrNotImplemented
}

func (s *ledgerStub) FinishAgentRun(_ context.Context, runID int64, in FinishAgentRun) error {
	s.log.Info("content stub: LedgerRepository.FinishAgentRun", "run", runID, "state", string(in.State))
	return ErrNotImplemented
}

var _ LayoutRepository = (*layoutStub)(nil)

// layoutStub implements LayoutRepository for the stub.
type layoutStub struct {
	log log.Logger
}

func (s *layoutStub) CreateWorkspace(_ context.Context, ws Workspace, firstTab Tab, firstPane Pane) (Created[NewWorkspace], error) {
	s.log.Info("content stub: LayoutRepository.CreateWorkspace",
		"id", ws.ID, "first_tab", firstTab.ID, "first_pane", firstPane.ID)
	return Created[NewWorkspace]{}, ErrNotImplemented
}

func (s *layoutStub) Snapshot(_ context.Context) (LayoutSnapshot, error) {
	s.log.Info("content stub: LayoutRepository.Snapshot")
	return LayoutSnapshot{}, ErrNotImplemented
}

func (s *layoutStub) Workspaces(_ context.Context) ([]Workspace, error) {
	s.log.Info("content stub: LayoutRepository.Workspaces")
	return nil, ErrNotImplemented
}

func (s *layoutStub) RenameWorkspace(_ context.Context, id, name string) (Workspace, error) {
	s.log.Info("content stub: LayoutRepository.RenameWorkspace", "id", id, "name", name)
	return Workspace{}, ErrNotImplemented
}

func (s *layoutStub) RecolourWorkspace(_ context.Context, id string, colour *string) (Workspace, error) {
	s.log.Info("content stub: LayoutRepository.RecolourWorkspace", "id", id, "set", colour != nil)
	return Workspace{}, ErrNotImplemented
}

func (s *layoutStub) ReorderWorkspaces(_ context.Context, ids []string) ([]Workspace, error) {
	s.log.Info("content stub: LayoutRepository.ReorderWorkspaces", "count", len(ids))
	return nil, ErrNotImplemented
}

func (s *layoutStub) DeleteWorkspace(_ context.Context, id string, next Replacement) error {
	s.log.Info("content stub: LayoutRepository.DeleteWorkspace", "id", id, "replacement_tab", next.TabID)
	return ErrNotImplemented
}

func (s *layoutStub) CreateTab(_ context.Context, tab Tab, firstPane Pane) (Created[NewTab], error) {
	s.log.Info("content stub: LayoutRepository.CreateTab",
		"id", tab.ID, "workspace", tab.WorkspaceID, "first_pane", firstPane.ID)
	return Created[NewTab]{}, ErrNotImplemented
}

func (s *layoutStub) CreateTabAfter(_ context.Context, tab Tab, firstPane Pane, after string) (Created[NewTab], error) {
	s.log.Info("content stub: LayoutRepository.CreateTabAfter",
		"id", tab.ID, "workspace", tab.WorkspaceID, "first_pane", firstPane.ID, "after", after)
	return Created[NewTab]{}, ErrNotImplemented
}

func (s *layoutStub) Tabs(_ context.Context, workspaceID string) ([]Tab, error) {
	s.log.Info("content stub: LayoutRepository.Tabs", "workspace", workspaceID)
	return nil, ErrNotImplemented
}

func (s *layoutStub) RenameTab(_ context.Context, id string, _ *string) (Tab, error) {
	s.log.Info("content stub: LayoutRepository.RenameTab", "id", id)
	return Tab{}, ErrNotImplemented
}

func (s *layoutStub) RecolourTab(_ context.Context, id string, _ *string) (Tab, error) {
	s.log.Info("content stub: LayoutRepository.RecolourTab", "id", id)
	return Tab{}, ErrNotImplemented
}

func (s *layoutStub) PinTab(_ context.Context, id string, pinned bool) (Tab, error) {
	s.log.Info("content stub: LayoutRepository.PinTab", "id", id, "pinned", pinned)
	return Tab{}, ErrNotImplemented
}

func (s *layoutStub) SetTabPanel(_ context.Context, id, view string, collapsed bool) (Tab, error) {
	s.log.Info("content stub: LayoutRepository.SetTabPanel", "id", id, "view", view, "collapsed", collapsed)
	return Tab{}, ErrNotImplemented
}

func (s *layoutStub) ReorderTabs(_ context.Context, workspaceID string, ids []string) ([]Tab, error) {
	s.log.Info("content stub: LayoutRepository.ReorderTabs", "workspace", workspaceID, "count", len(ids))
	return nil, ErrNotImplemented
}

func (s *layoutStub) DeleteTab(_ context.Context, id string, next Replacement) error {
	s.log.Info("content stub: LayoutRepository.DeleteTab", "id", id, "replacement_tab", next.TabID)
	return ErrNotImplemented
}

func (s *layoutStub) CheckDeleteTab(_ context.Context, id string, next Replacement) error {
	s.log.Info("content stub: LayoutRepository.CheckDeleteTab", "id", id, "replacement_tab", next.TabID)
	return ErrNotImplemented
}

func (s *layoutStub) CreatePane(_ context.Context, pane Pane) (Created[Pane], error) {
	s.log.Info("content stub: LayoutRepository.CreatePane", "id", pane.ID, "tab", pane.TabID)
	return Created[Pane]{}, ErrNotImplemented
}

func (s *layoutStub) Panes(_ context.Context, tabID string) ([]Pane, error) {
	s.log.Info("content stub: LayoutRepository.Panes", "tab", tabID)
	return nil, ErrNotImplemented
}

func (s *layoutStub) DeletePane(_ context.Context, id string, next Replacement) error {
	s.log.Info("content stub: LayoutRepository.DeletePane", "id", id, "replacement_tab", next.TabID)
	return ErrNotImplemented
}

func (s *layoutStub) SetPaneCwd(_ context.Context, paneID, cwd string) (Pane, error) {
	s.log.Info("content stub: LayoutRepository.SetPaneCwd", "pane", paneID, "cwd", cwd)
	return Pane{}, ErrNotImplemented
}

func (s *layoutStub) MovePane(_ context.Context, paneID, tabID string) (Pane, error) {
	s.log.Info("content stub: LayoutRepository.MovePane", "pane", paneID, "tab", tabID)
	return Pane{}, ErrNotImplemented
}

func (s *layoutStub) PaneCwd(_ context.Context, paneID string) (string, error) {
	s.log.Info("content stub: LayoutRepository.PaneCwd", "pane", paneID)
	return "", ErrNotImplemented
}

func (s *layoutStub) TabForPane(_ context.Context, paneID string) (string, error) {
	s.log.Info("content stub: LayoutRepository.TabForPane", "pane", paneID)
	return "", ErrNotImplemented
}

func (s *layoutStub) WorkspaceForPane(_ context.Context, paneID string) (string, error) {
	s.log.Info("content stub: LayoutRepository.WorkspaceForPane", "pane", paneID)
	return "", ErrNotImplemented
}

func (s *layoutStub) ClearWindow(_ context.Context) error {
	s.log.Info("content stub: LayoutRepository.ClearWindow")
	return ErrNotImplemented
}

func (*ledgerStub) AgentChat(_ context.Context, anchor, _ string) (AgentChat, error) {
	return AgentChat{Conversation: anchor}, nil
}

func (*ledgerStub) SetAgentChat(context.Context, string, string, AgentChat) error {
	return ErrNotImplemented
}
