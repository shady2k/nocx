package assistant

// The execution layer: one function per executable tool, each running the
// tool against ITS narrowed capability (design §6.6 — the only step that
// differs, and it differs by exactly the declaration row). The middleware
// sequences and enforces; this layer performs. An executor never re-checks
// the grant — it cannot: it holds only the capability, which is already
// scoped to the grant (ADR-0028 decision 4).
//
// The window contract (design §4.4): every tool that returns text returns a
// window — total, an explicit window, and a statement of which window was
// actually returned — so one files.read on a large log cannot consume the
// context the run needs. The window is the tool's own return contract
// (contracts/tools/files.read.schema.json states it), not a parameter.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/apifetch"
	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/httppolicy"
	"github.com/shady2k/nocx/internal/note"
	"github.com/shady2k/nocx/internal/snippet"
)

type toolBoundContextKey struct{}

func withToolBound(ctx context.Context, bound agenttools.ResultBound) context.Context {
	return context.WithValue(ctx, toolBoundContextKey{}, bound)
}

func toolBound(ctx context.Context) (agenttools.ResultBound, error) {
	bound, ok := ctx.Value(toolBoundContextKey{}).(agenttools.ResultBound)
	if !ok || !bound.Valid() {
		return agenttools.ResultBound{}, errors.New("agent tool: missing result bound")
	}
	return bound, nil
}

// executors maps tool name to the function that runs it against its narrowed
// capability. One entry per executable tool. The middleware consults it only
// after the declaration's Narrow produced a capability; a tool that executes
// InGo must have an entry here, enforced by TestExecutorsCoverTheRegistry
// (a new row with a Narrow but no executor is a registration that cannot
// run).
var executors = map[string]func(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error){
	"fetch.url":              executeFetchURL,
	"files.read":             executeFilesRead,
	"files.list":             executeFilesList,
	"files.search":           executeFilesSearch,
	"files.edit":             executeFilesEdit,
	"files.create":           executeFilesCreate,
	"session.list":           executeSessionListTool,
	"session.read":           executeSessionReadTool,
	"session.keys":           executeSessionKeysTool,
	"session.message":        executeSessionMessageTool,
	"notes.search":           executeNotesSearch,
	"notes.create":           executeNotesCreate,
	"notes.update":           executeNotesUpdate,
	"notes.delete":           executeNotesDelete,
	"snippets.list":          executeSnippetsList,
	"snippets.create":        executeSnippetsCreate,
	"snippets.update":        executeSnippetsUpdate,
	"snippets.delete":        executeSnippetsDelete,
	"snippets.reorder":       executeSnippetsReorder,
	"workers.holdings":       executeWorkerHoldings,
	"workers.spawn":          executeWorkerSpawn,
	"workers.say":            executeWorkerSay,
	"workers.close":          executeWorkerClose,
	"workers.removeCheckout": executeWorkerRemoveCheckout,
	"workers.inbox":          executeWorkerInbox,
	"workers.report":         executeWorkerReport,
}

// toolSeams is the per-RUN infrastructure an executor may need and the
// capability must never hold: the capability is authority (ADR-0028 decision
// 4 — the dispatcher narrows, it does not check), while the session ledger is
// wiring, exactly as the renderer requester is for InRenderer tools.
type toolSeams struct {
	sessions         SessionSource
	screenCapture    ScreenCaptureSource
	noteOperation    capability.NoteOperation
	snippetOperation capability.SnippetOperation
	fetcher          apifetch.TextFetcher
	snapshots        *runSnapshots
	runID            string
	// expansions asks ONE live shell what the safe expansions in a proposed
	// command currently read as (nocx-4h0m7.5). Nil is the ordinary shape
	// for every caller that is not the transport, and it is also the
	// product's honest answer wherever our integration is not deployed:
	// expand nothing, mark every variable unresolved, say so.
	expansions ExpansionSource
	// scripts reads the whole of a file a proposed command NAMES, so the
	// approval question shows `deploy.sh` and not only the words
	// `bash deploy.sh` (nocx-872jc.3). Nil is the ordinary shape for every
	// caller that is not the transport, and the honest answer wherever
	// nothing can reach the machine: nothing is read and the window says so.
	scripts ScriptSource
	// cwd is where this run was asked from — the directory the question
	// carried and the ledger recorded with it. It is here because it is the
	// only thing that turns `deploy.sh` into a path, and a reading resolved
	// against a guessed directory would show the WRONG file, which is the
	// one failure on this surface a person cannot see.
	cwd string
	// workerStore is the worker record. Nil is the ordinary shape for every caller
	// that is not the transport, and it is also the honest answer where the
	// encrypted store never opened: the tools refuse and say so, rather than
	// starting a worker into a record that would not hold it.
	workerStore WorkerRecord
	// workerEnvironment names the environment a spawn would reach. It is a
	// SEAM value and not an argument for the reason resourceLocalEnvironment
	// is a constant: the spawner opens a local session, so a parameter would
	// let the model name an environment nothing could deliver.
	workerEnvironment string
	// paneAccessBinder mints THIS run's DescendantPaneAccess/SessionReads
	// (PaneAccessBinder, kernel.go) — nil is the honest shape for a caller
	// that never wired one, which leaves every sessionId naming a
	// descendant refused rather than guessed at.
	paneAccessBinder PaneAccessBinder
	// files is the pane's own file binding, handed through to the capability
	// constructors so the file tools act on the pane's host rather than on this
	// machine (stage 10, ADR-anntnxdj §5). Nil is a run with no binding, which
	// builds no file capability at all.
	files filesystem.HandleSource
	// questioner is the authority seam to the approval service (Questioner,
	// kernel.go): an Ask blocks the call on the person's answer. Nil is a
	// caller with no person to ask, where every ask is refused.
	questioner Questioner
	// freshGrant mints the run's authority again from the policy as it stands
	// NOW (ADR-anntnxdj §3, "refreshed after an answer"). The pipeline calls
	// it once, on a call a person was asked about, and the call goes on under
	// what it returns — the guards and the capability read the fresh grant,
	// not the one minted when the run was admitted. Nil is a caller with no
	// mint: a call that waited runs on its admission grant, and an expired one
	// is refused.
	freshGrant func() *content.Grant
}

type noteSearchRow struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Excerpt   string `json:"excerpt"`
	UpdatedAt int64  `json:"updatedAt"`
	Body      string `json:"body,omitempty"`
}

type notesSearchResult struct {
	Notes     []noteSearchRow `json:"notes"`
	Truncated bool            `json:"truncated"`
	Dropped   int             `json:"dropped"`
}

type noteMutationResult struct {
	Status string    `json:"status"`
	Note   note.Note `json:"note"`
}

type contentDeleteResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type snippetsListResult struct {
	Snippets  []snippet.Snippet `json:"snippets"`
	Truncated bool              `json:"truncated"`
	Dropped   int               `json:"dropped"`
}

type snippetMutationResult struct {
	Status  string          `json:"status"`
	Snippet snippet.Snippet `json:"snippet"`
}

type snippetsReorderResult struct {
	Snippets []snippet.Snippet `json:"snippets"`
}

func contentScope(cap agenttools.Capability, tool string) (*agenttools.ContentScope, error) {
	scope, ok := cap.(*agenttools.ContentScope)
	if !ok {
		return nil, fmt.Errorf("%s: capability is %T, not *agenttools.ContentScope", tool, cap)
	}
	return scope, nil
}

func requireContentFamily(scope *agenttools.ContentScope, tool, family string) error {
	if !scope.Allows(family) {
		return fmt.Errorf("%s: %s library is outside the run's grant", tool, family)
	}
	return nil
}

func requireContentItem(scope *agenttools.ContentScope, tool, kind, id string) error {
	if !scope.Allows(kind + "/" + id) {
		return fmt.Errorf("%s: %s/%s is outside the run's grant", tool, kind, id)
	}
	return nil
}

func executeFetchURL(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, ok := cap.(*agenttools.URLScope)
	if !ok {
		return "", fmt.Errorf("fetch.url: capability is %T, not *agenttools.URLScope", cap)
	}
	var p struct {
		URL      string `json:"url"`
		Start    *int64 `json:"start"`
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("fetch.url: args: %w", err)
	}
	if !scope.Allows(p.URL) {
		return "", errors.New("fetch.url: URL is outside the run's destination grant")
	}
	// EVERY redirect hop is judged by the same grant, through the same
	// predicate: a chain that walked off the granted endpoint would return
	// another endpoint's document under the URL the person granted
	// (design §5.4). The guard rides the context, which is what survives
	// into each hop.
	ctx = httppolicy.WithRedirectGuard(ctx, func(hop *url.URL) error {
		if !scope.Allows(hop.String()) {
			return fmt.Errorf("fetch.url: the redirect to %s is outside the run's destination grant", hop.Redacted())
		}
		return nil
	})
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	start := int64(0)
	if p.Start != nil {
		start = *p.Start
	}
	if seams.snapshots == nil {
		return "", errors.New("fetch.url: snapshot store is unavailable")
	}
	result, err := seams.snapshots.Fetch(ctx, seams.fetcher, seams.runID, p.URL, start, p.Revision, bound.MaxBytes)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("fetch.url: result: %w", err)
	}
	return string(raw), nil
}

func executeNotesSearch(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "notes.search")
	if err != nil {
		return "", err
	}
	var p struct {
		Query string `json:"query"`
		ID    string `json:"id"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("notes.search: args: %w", unmarshalErr)
	}
	if seams.noteOperation == nil {
		return "", errors.New("notes.search: notes operation is unavailable")
	}
	var result notesSearchResult
	err = seams.noteOperation.Run(ctx, func(callCtx context.Context, svc capability.NoteService) error {
		if p.ID != "" {
			if itemErr := requireContentItem(scope, "notes.search", "note", p.ID); itemErr != nil {
				return itemErr
			}
			n, getErr := svc.Get(callCtx, p.ID)
			if getErr != nil {
				return getErr
			}
			result.Notes = []noteSearchRow{{ID: n.ID, Title: n.Title, Body: n.Body, UpdatedAt: n.UpdatedAt}}
			return nil
		}
		if rootErr := requireContentFamily(scope, "notes.search", "note"); rootErr != nil {
			return rootErr
		}
		rows, searchErr := svc.Search(callCtx, p.Query)
		if searchErr != nil {
			return searchErr
		}
		for _, row := range rows {
			if scope.Allows("note/" + row.ID) {
				result.Notes = append(result.Notes, noteSearchRow{
					ID: row.ID, Title: row.Title, Excerpt: row.Excerpt, UpdatedAt: row.UpdatedAt,
				})
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	return marshalBoundedNotes(result.Notes, bound.MaxBytes)
}

func executeNotesCreate(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "notes.create")
	if err != nil {
		return "", err
	}
	var p struct {
		Body string `json:"body"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("notes.create: args: %w", unmarshalErr)
	}
	if rootErr := requireContentFamily(scope, "notes.create", "note"); rootErr != nil {
		return "", rootErr
	}
	if seams.noteOperation == nil {
		return "", errors.New("notes.create: notes operation is unavailable")
	}
	var out noteMutationResult
	err = seams.noteOperation.Run(ctx, func(callCtx context.Context, svc capability.NoteService) error {
		n, createErr := svc.Create(callCtx, p.Body)
		out = noteMutationResult{Status: "created", Note: n}
		return createErr
	})
	if err != nil {
		return "", err
	}
	return marshalResult(out)
}

func executeNotesUpdate(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "notes.update")
	if err != nil {
		return "", err
	}
	var p struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("notes.update: args: %w", unmarshalErr)
	}
	if itemErr := requireContentItem(scope, "notes.update", "note", p.ID); itemErr != nil {
		return "", itemErr
	}
	if seams.noteOperation == nil {
		return "", errors.New("notes.update: notes operation is unavailable")
	}
	var out noteMutationResult
	err = seams.noteOperation.Run(ctx, func(callCtx context.Context, svc capability.NoteService) error {
		n, updateErr := svc.Update(callCtx, p.ID, p.Body)
		out = noteMutationResult{Status: "updated", Note: n}
		return updateErr
	})
	if err != nil {
		return "", err
	}
	return marshalResult(out)
}

func executeNotesDelete(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "notes.delete")
	if err != nil {
		return "", err
	}
	var p struct {
		ID string `json:"id"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("notes.delete: args: %w", unmarshalErr)
	}
	if itemErr := requireContentItem(scope, "notes.delete", "note", p.ID); itemErr != nil {
		return "", itemErr
	}
	if seams.noteOperation == nil {
		return "", errors.New("notes.delete: notes operation is unavailable")
	}
	err = seams.noteOperation.Run(ctx, func(callCtx context.Context, svc capability.NoteService) error {
		return svc.Delete(callCtx, p.ID)
	})
	if err != nil {
		return "", err
	}
	return marshalResult(contentDeleteResult{ID: p.ID, Status: "deleted"})
}

func executeSnippetsList(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "snippets.list")
	if err != nil {
		return "", err
	}
	if rootErr := requireContentFamily(scope, "snippets.list", "snippet"); rootErr != nil {
		return "", rootErr
	}
	if seams.snippetOperation == nil {
		return "", errors.New("snippets.list: snippets operation is unavailable")
	}
	var snippets []snippet.Snippet
	err = seams.snippetOperation.Run(ctx, func(_ context.Context, svc capability.SnippetService) error {
		var listErr error
		snippets, listErr = svc.List()
		return listErr
	})
	if err != nil {
		return "", err
	}
	filtered := snippets[:0]
	for _, item := range snippets {
		if scope.Allows("snippet/" + item.ID) {
			filtered = append(filtered, item)
		}
	}
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	return marshalBoundedSnippets(filtered, bound.MaxBytes)
}

func executeSnippetsCreate(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "snippets.create")
	if err != nil {
		return "", err
	}
	var p struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("snippets.create: args: %w", unmarshalErr)
	}
	if rootErr := requireContentFamily(scope, "snippets.create", "snippet"); rootErr != nil {
		return "", rootErr
	}
	if seams.snippetOperation == nil {
		return "", errors.New("snippets.create: snippets operation is unavailable")
	}
	var out snippetMutationResult
	err = seams.snippetOperation.Run(ctx, func(_ context.Context, svc capability.SnippetService) error {
		item, createErr := svc.Create(p.Title, p.Body)
		out = snippetMutationResult{Status: "created", Snippet: item}
		return createErr
	})
	if err != nil {
		return "", err
	}
	return marshalResult(out)
}

func executeSnippetsUpdate(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "snippets.update")
	if err != nil {
		return "", err
	}
	var p struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("snippets.update: args: %w", unmarshalErr)
	}
	if itemErr := requireContentItem(scope, "snippets.update", "snippet", p.ID); itemErr != nil {
		return "", itemErr
	}
	if seams.snippetOperation == nil {
		return "", errors.New("snippets.update: snippets operation is unavailable")
	}
	var out snippetMutationResult
	err = seams.snippetOperation.Run(ctx, func(_ context.Context, svc capability.SnippetService) error {
		item, updateErr := svc.Update(p.ID, p.Title, p.Body)
		out = snippetMutationResult{Status: "updated", Snippet: item}
		return updateErr
	})
	if err != nil {
		return "", err
	}
	return marshalResult(out)
}

func executeSnippetsDelete(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "snippets.delete")
	if err != nil {
		return "", err
	}
	var p struct {
		ID string `json:"id"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("snippets.delete: args: %w", unmarshalErr)
	}
	if itemErr := requireContentItem(scope, "snippets.delete", "snippet", p.ID); itemErr != nil {
		return "", itemErr
	}
	if seams.snippetOperation == nil {
		return "", errors.New("snippets.delete: snippets operation is unavailable")
	}
	err = seams.snippetOperation.Run(ctx, func(_ context.Context, svc capability.SnippetService) error {
		return svc.Delete(p.ID)
	})
	if err != nil {
		return "", err
	}
	return marshalResult(contentDeleteResult{ID: p.ID, Status: "deleted"})
}

func executeSnippetsReorder(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	scope, err := contentScope(cap, "snippets.reorder")
	if err != nil {
		return "", err
	}
	if rootErr := requireContentFamily(scope, "snippets.reorder", "snippet"); rootErr != nil {
		return "", rootErr
	}
	var p struct {
		IDs []string `json:"ids"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("snippets.reorder: args: %w", unmarshalErr)
	}
	if seams.snippetOperation == nil {
		return "", errors.New("snippets.reorder: snippets operation is unavailable")
	}
	var out []snippet.Snippet
	err = seams.snippetOperation.Run(ctx, func(_ context.Context, svc capability.SnippetService) error {
		var reorderErr error
		out, reorderErr = svc.Reorder(p.IDs)
		return reorderErr
	})
	if err != nil {
		return "", err
	}
	return marshalResult(snippetsReorderResult{Snippets: out})
}

func marshalResult(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("agent tool: marshal result: %w", err)
	}
	return string(b), nil
}

func marshalBoundedNotes(rows []noteSearchRow, max int64) (string, error) {
	for count := len(rows); count >= 0; count-- {
		out := notesSearchResult{Notes: rows[:count], Truncated: count != len(rows), Dropped: len(rows) - count}
		b, err := json.Marshal(out)
		if err != nil {
			return "", fmt.Errorf("notes.search: marshal result: %w", err)
		}
		if int64(len(b)) <= max {
			return string(b), nil
		}
	}
	return "", errors.New("notes.search: result bound is too small for its contract")
}

func marshalBoundedSnippets(rows []snippet.Snippet, max int64) (string, error) {
	for count := len(rows); count >= 0; count-- {
		out := snippetsListResult{Snippets: rows[:count], Truncated: count != len(rows), Dropped: len(rows) - count}
		b, err := json.Marshal(out)
		if err != nil {
			return "", fmt.Errorf("snippets.list: marshal result: %w", err)
		}
		if int64(len(b)) <= max {
			return string(b), nil
		}
	}
	return "", errors.New("snippets.list: result bound is too small for its contract")
}

func executeSessionListTool(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	reader, ok := cap.(*agenttools.SessionReader)
	if !ok {
		return "", fmt.Errorf("session.list: capability is %T, not *agenttools.SessionReader", cap)
	}
	return executeSessionList(ctx, reader, seams.sessions, args)
}

// executeSessionReadTool is session.read's InGo-executor-map entry — the
// tool ENDPOINT's path (runDeclaredTool consults this map regardless of the
// declaration's own Executes, unlike the kernel's dispatch switch). The
// session ledger and own-screen capture are explicit run seams; descendant
// reads continue to use PaneReader on the narrowed capability.
func executeSessionReadTool(ctx context.Context, cap agenttools.Capability, args json.RawMessage, seams toolSeams) (string, error) {
	reader, ok := cap.(*agenttools.SessionDescendantCapability)
	if !ok {
		return "", fmt.Errorf("session.read: capability is %T, not *agenttools.SessionDescendantCapability", cap)
	}
	return executeSessionRead(ctx, reader, seams.sessions, seams.screenCapture, args)
}

// executeSessionKeysTool is session.keys' InGo-executor-map entry (design
// §6.4, §6.5, Task 9), the same InGo path executeSessionReadTool takes: it
// carries no renderer requester and needs none, since a descendant's write
// path travels on the capability's SessionKeys field, never through a
// requester.
func executeSessionKeysTool(ctx context.Context, cap agenttools.Capability, args json.RawMessage, _ toolSeams) (string, error) {
	reader, ok := cap.(*agenttools.SessionDescendantCapability)
	if !ok {
		return "", fmt.Errorf("session.keys: capability is %T, not *agenttools.SessionDescendantCapability", cap)
	}
	return executeSessionKeys(ctx, reader, args)
}

// executeSessionMessageTool is session.message's InGo-executor-map entry
// (design §8, Task 10), the same InGo path executeSessionKeysTool takes: no
// renderer requester is needed, since a descendant's message path travels on
// the capability's SessionMessages field.
func executeSessionMessageTool(ctx context.Context, cap agenttools.Capability, args json.RawMessage, _ toolSeams) (string, error) {
	reader, ok := cap.(*agenttools.SessionDescendantCapability)
	if !ok {
		return "", fmt.Errorf("session.message: capability is %T, not *agenttools.SessionDescendantCapability", cap)
	}
	return executeSessionMessage(ctx, reader, args)
}

// filesReadResult is the tool's return: total (the file's size), the window
// that was ACTUALLY returned (which clamps to the file — a window past the
// end is answered honestly, never as an error), and the text. Binary content
// is reported as data, not pasted: Binary=true and no text.
type filesReadResult struct {
	Path      string          `json:"path"`
	Total     int64           `json:"total"`
	Revision  string          `json:"revision"`
	Window    filesReadWindow `json:"window"`
	Seen      filesReadSeen   `json:"seen"`
	Returned  int64           `json:"returned"`
	Truncated bool            `json:"truncated,omitempty"`
	Dropped   int64           `json:"dropped,omitempty"`
	Remaining int64           `json:"remaining,omitempty"`
	Binary    bool            `json:"binary,omitempty"`
	Text      string          `json:"text,omitempty"`
}

type filesReadWindow struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

type filesReadSeen struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// executeFilesRead runs the files.read tool: read the named path through the
// scoped capability (the grant's paths), return the window. The capability
// refuses an out-of-scope path structurally; the policy already refused or
// escalated it at the gate, and this refusal is the backstop that holds even
// if the policy is bypassed.
func executeFilesRead(ctx context.Context, cap agenttools.Capability, args json.RawMessage, _ toolSeams) (string, error) {
	scoped, ok := cap.(*filesystem.ScopedReader)
	if !ok {
		return "", fmt.Errorf("files.read: capability is %T, not *filesystem.ScopedReader", cap)
	}
	var p struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("files.read: args: %w", err)
	}
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	snapshot, err := scoped.ReadSnapshot(ctx, p.Path, bound.MaxBytes)
	if err != nil {
		return "", err
	}
	truncated := snapshot.WindowEnd < snapshot.Total
	out := filesReadResult{
		Path:      p.Path,
		Total:     snapshot.Total,
		Revision:  snapshot.Revision,
		Window:    filesReadWindow{Start: 0, End: snapshot.WindowEnd},
		Seen:      filesReadSeen{Start: snapshot.SeenStart, End: snapshot.SeenEnd},
		Returned:  snapshot.WindowEnd,
		Truncated: truncated,
		Binary:    snapshot.Binary,
		Text:      snapshot.Text,
	}
	if truncated {
		out.Dropped = snapshot.Total - snapshot.WindowEnd
		out.Remaining = out.Dropped
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("files.read: marshal result: %w", err)
	}
	return string(b), nil
}

// A CAPABILITY REFUSAL LEAVES THESE TOOLS AS AN ERROR (nocx-4yjwk.5).
//
// files.edit and files.create answer an editor failure as a tool result —
// {"status":"refused"} with the editor's own reason — and that is right for a
// FAILURE: a stale revision, an unwritable file, a patch that does not apply
// are outcomes the model must read and act on, and they name only what the
// model already named. It is wrong for the narrowed capability's ErrOutOfScope,
// which is not a failure at all but the enforcement refusing a call it cannot
// express — a policy fact, whose stringification names an absolute path outside
// the grant and the shape of the fence that stopped it. Answered here, it
// reached the model verbatim, which is exactly what refusalResult's contract
// forbids.
//
// So the capability refusal is HANDED UP rather than answered: the kernel's one
// predicate recognises it at the single seam that decides fault-or-answer
// (kernel.go step 6c, nocx-4yjwk.3) and returns OUR sentence. That is a second
// CALL SITE of capabilityRefusal, deliberately, and not a second predicate —
// the alternative, minting our sentence here, would put the fault-or-answer
// decision back in each tool, which is the spread that made files.read and
// these two disagree in the first place.
//
// The interval: from the capability's refusal — nothing was written, and the
// error carries no result — until the kernel closes the attempt and returns
// refusalResult(RefusedOutOfScope). Every other error keeps the result it had.
type filesMutationResult struct {
	Path     string `json:"path"`
	Status   string `json:"status"`
	Revision string `json:"revision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// filesListEntry is one row of a files.list answer. The fields mirror the
// provider's Entry rather than the whole of it: a model needs the name, the
// kind, the size and where a symlink points, and `mode` is a number it cannot
// act on. modTime is the same RFC3339 form the Files panel puts on the wire,
// because a second time format is a second thing to get wrong.
type filesListEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Size       int64  `json:"size"`
	ModTime    string `json:"modTime,omitempty"`
	LinkTarget string `json:"linkTarget,omitempty"`
}

// filesQuerySkipped is what a files.list traversal refused to enter or
// search: the counts mean the same thing in each tool and a listing that hid
// something must say so (design: a soft omission is visible in the product,
// not only in a log). The count names the list answer omits, and the list
// contract's `skipped` requires only the two it always has.
type filesQuerySkipped struct {
	GitDirs     int `json:"gitDirs"`
	Symlinks    int `json:"symlinks"`
	BinaryFiles int `json:"binaryFiles,omitempty"`
}

// filesSearchSkipped is what a files.search traversal refused to enter or
// read. BinaryFiles ALWAYS serializes — a search in a tree with no binary
// file answers "binaryFiles": 0, not a missing field — because the files.search
// contract requires the name (blocker #2, nocx-a62cl.11.3).
type filesSearchSkipped struct {
	GitDirs     int `json:"gitDirs"`
	Symlinks    int `json:"symlinks"`
	BinaryFiles int `json:"binaryFiles"`
}

type filesListResult struct {
	Path      string            `json:"path"`
	Recursive bool              `json:"recursive"`
	Entries   []filesListEntry  `json:"entries"`
	Truncated bool              `json:"truncated"`
	Skipped   filesQuerySkipped `json:"skipped"`
}

type filesSearchMatchRow struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

type filesSearchResult struct {
	Path      string                `json:"path"`
	Pattern   string                `json:"pattern"`
	Matches   []filesSearchMatchRow `json:"matches"`
	Files     int                   `json:"files"`
	Truncated bool                  `json:"truncated"`
	Skipped   filesSearchSkipped    `json:"skipped"`
}

// executeFilesList runs files.list: walk the named directory through the
// scoped capability and answer as many entries as the declared bound holds.
//
// The bound is applied WHILE WALKING rather than after: a tree larger than
// 64 KiB would otherwise be read in full — one List RPC per directory, and on
// a host behind the helper that is round trips nobody gets back — only to be
// thrown away at the end. The visitor returns ErrStopWalk when the next row
// would not fit, which the walk answers as a clean end, and the answer says
// truncated. A trailing trim then guarantees the marshalled document fits,
// because the envelope (path, skipped counts) is not known until the walk is
// over.
func executeFilesList(ctx context.Context, cap agenttools.Capability, args json.RawMessage, _ toolSeams) (string, error) {
	scoped, ok := cap.(*filesystem.ScopedReader)
	if !ok {
		return "", fmt.Errorf("files.list: capability is %T, not *filesystem.ScopedReader", cap)
	}
	var p struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("files.list: args: %w", err)
	}
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	entries := make([]filesListEntry, 0, 64)
	var spent int64
	truncated := false
	stats, walkErr := scoped.Walk(ctx, p.Path, p.Recursive, func(entry filesystem.Entry) error {
		row := filesListEntryOf(entry)
		cost, costErr := recordCost(row)
		if costErr != nil {
			return costErr
		}
		if spent+cost > bound.MaxBytes {
			truncated = true
			return filesystem.ErrStopWalk
		}
		spent += cost
		entries = append(entries, row)
		return nil
	})
	if walkErr != nil {
		return "", walkErr
	}
	result := filesListResult{
		Path:      p.Path,
		Recursive: p.Recursive,
		Truncated: truncated,
		Skipped:   filesQuerySkippedOf(stats, 0),
	}
	return marshalFilesListWithin(result, entries, truncated, bound.MaxBytes)
}

// executeFilesSearch runs files.search: walk the named directory, read every
// regular file, and answer the matching lines the declared bound holds. The
// same early stop applies, and for a stronger reason than in the listing:
// every file costs one Read RPC, so continuing to count what will be thrown
// away is the most expensive way to produce the same answer.
func executeFilesSearch(ctx context.Context, cap agenttools.Capability, args json.RawMessage, _ toolSeams) (string, error) {
	scoped, ok := cap.(*filesystem.ScopedReader)
	if !ok {
		return "", fmt.Errorf("files.search: capability is %T, not *filesystem.ScopedReader", cap)
	}
	var p struct {
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("files.search: args: %w", err)
	}
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	matches := make([]filesSearchMatchRow, 0, 32)
	var spent int64
	truncated := false
	stats, searchErr := scoped.Search(ctx, p.Path, p.Pattern, func(m filesystem.Match) error {
		row := filesSearchMatchRow{Path: m.Path, Line: m.Line, Text: m.Text}
		cost, costErr := recordCost(row)
		if costErr != nil {
			return costErr
		}
		if spent+cost > bound.MaxBytes {
			truncated = true
			return filesystem.ErrStopWalk
		}
		spent += cost
		matches = append(matches, row)
		return nil
	})
	if searchErr != nil {
		return "", searchErr
	}
	result := filesSearchResult{
		Path:      p.Path,
		Pattern:   p.Pattern,
		Files:     stats.Files,
		Truncated: truncated,
		Skipped:   filesSearchSkippedOf(stats.WalkStats, stats.BinaryFiles),
	}
	return marshalFilesSearchWithin(result, matches, truncated, bound.MaxBytes)
}

func filesListEntryOf(entry filesystem.Entry) filesListEntry {
	row := filesListEntry{
		Name: entry.Name,
		Path: entry.Path,
		Kind: string(entry.Kind),
		Size: entry.Size,
	}
	if !entry.ModTime.IsZero() {
		row.ModTime = entry.ModTime.UTC().Format(time.RFC3339Nano)
	}
	if entry.Kind == filesystem.KindSymlink {
		row.LinkTarget = entry.LinkTarget
	}
	return row
}

func filesQuerySkippedOf(stats filesystem.WalkStats, binaryFiles int) filesQuerySkipped {
	return filesQuerySkipped{GitDirs: stats.GitDirs, Symlinks: stats.Symlinks, BinaryFiles: binaryFiles}
}

func filesSearchSkippedOf(stats filesystem.WalkStats, binaryFiles int) filesSearchSkipped {
	return filesSearchSkipped{GitDirs: stats.GitDirs, Symlinks: stats.Symlinks, BinaryFiles: binaryFiles}
}

// recordCost is the row's own JSON cost plus the separator that follows it,
// which is what makes the running total an upper bound on the array rather
// than an estimate that can be wrong in the dangerous direction.
func recordCost(row any) (int64, error) {
	b, err := json.Marshal(row)
	if err != nil {
		return 0, fmt.Errorf("agent tool: marshal a result row: %w", err)
	}
	return int64(len(b)) + 1, nil
}

// marshalFilesListWithin completes a listing and enforces the bound exactly:
// the running total bounded the ARRAY, and this bounds the DOCUMENT by
// dropping rows from the tail until it fits. Dropping is drop-tail, the only
// truncation policy a declaration may name, and every drop sets truncated so
// the result never looks complete.
func marshalFilesListWithin(result filesListResult, entries []filesListEntry, truncated bool, max int64) (string, error) {
	for count := len(entries); count >= 0; count-- {
		result.Entries = entries[:count]
		result.Truncated = truncated || count != len(entries)
		b, err := json.Marshal(result)
		if err != nil {
			return "", fmt.Errorf("files.list: marshal result: %w", err)
		}
		if int64(len(b)) <= max {
			return string(b), nil
		}
	}
	return "", errors.New("files.list: result bound is too small for its contract")
}

func marshalFilesSearchWithin(result filesSearchResult, matches []filesSearchMatchRow, truncated bool, max int64) (string, error) {
	for count := len(matches); count >= 0; count-- {
		result.Matches = matches[:count]
		result.Truncated = truncated || count != len(matches)
		b, err := json.Marshal(result)
		if err != nil {
			return "", fmt.Errorf("files.search: marshal result: %w", err)
		}
		if int64(len(b)) <= max {
			return string(b), nil
		}
	}
	return "", errors.New("files.search: result bound is too small for its contract")
}

func executeFilesEdit(ctx context.Context, cap agenttools.Capability, args json.RawMessage, _ toolSeams) (string, error) {
	if _, err := toolBound(ctx); err != nil {
		return "", err
	}
	editor, ok := cap.(*filesystem.ScopedEditor)
	if !ok {
		return "", fmt.Errorf("files.edit: capability is %T, not *filesystem.ScopedEditor", cap)
	}
	var p struct {
		Path     string `json:"path"`
		Revision string `json:"revision"`
		Patch    string `json:"patch"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("files.edit: args: %w", err)
	}
	result, err := editor.Edit(ctx, p.Path, p.Revision, p.Patch)
	if err != nil {
		if reason, _ := capabilityRefusal(err); reason != "" {
			return "", err
		}
		return marshalFilesMutation(filesMutationResult{Path: p.Path, Status: "refused", Reason: err.Error()})
	}
	return marshalFilesMutation(filesMutationResult{Path: p.Path, Status: "applied", Revision: result.Revision})
}

func executeFilesCreate(ctx context.Context, cap agenttools.Capability, args json.RawMessage, _ toolSeams) (string, error) {
	if _, err := toolBound(ctx); err != nil {
		return "", err
	}
	editor, ok := cap.(*filesystem.ScopedEditor)
	if !ok {
		return "", fmt.Errorf("files.create: capability is %T, not *filesystem.ScopedEditor", cap)
	}
	var p struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("files.create: args: %w", err)
	}
	result, err := editor.Create(ctx, p.Path, p.Content)
	if err != nil {
		if reason, _ := capabilityRefusal(err); reason != "" {
			return "", err
		}
		return marshalFilesMutation(filesMutationResult{Path: p.Path, Status: "refused", Reason: err.Error()})
	}
	return marshalFilesMutation(filesMutationResult{Path: p.Path, Status: "created", Revision: result.Revision})
}

func marshalFilesMutation(result filesMutationResult) (string, error) {
	b, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("files mutation: marshal result: %w", err)
	}
	return string(b), nil
}

// ── the frame vocabulary (design §4.1: a tool reads the screen through the
//    renderer, because the renderer owns the grid — AD-6) ──────────────────
//
// These types outlived the readScreen tool that introduced them. `session.read`
// took that tool's job (nocx-2ryxf.1) and `run` returns the same window shape,
// so the window, the cursor, the capture identity and the frame decode are
// shared here rather than restated per tool. The names still say `readScreen`
// because the frame wire vocabulary they mirror does; renaming them is a
// separate, mechanical change.

type readScreenWindow struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type readScreenCursor struct {
	Line int `json:"line"`
	Col  int `json:"col"`
}

// readScreenIdent is the capture identity the frame carried (buffer
// instance, geometry, generation) — the same facts the push path records,
// consumed here in the minimal shape this tool's return needs.
type readScreenIdent struct {
	Buffer struct {
		Kind     string `json:"kind"`
		Instance uint64 `json:"instance"`
	} `json:"buffer"`
	Cols       int `json:"cols"`
	Rows       int `json:"rows"`
	Generation int `json:"generation"`
}

// frameBodyWire is this tool's consumer view of the coherent backend capture
// returned by the requester (rows, cursor, identity, and absolute range). The
// helper owns frame production; this decode reads only the fields the session.read
// result needs and never recreates terminal interpretation in the coordinator.
type frameRangeWire struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type frameBodyWire struct {
	Floor int `json:"floor"`
	Total int `json:"total"`
	Rows  []struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	} `json:"rows"`
	Cursor *struct {
		Line int `json:"line"`
		Col  int `json:"col"`
	} `json:"cursor"`
	Identity *struct {
		Buffer struct {
			Kind     string `json:"kind"`
			Instance uint64 `json:"instance"`
		} `json:"buffer"`
		Cols       int `json:"cols"`
		Rows       int `json:"rows"`
		Generation int `json:"generation"`
	} `json:"identity"`
	Range *frameRangeWire `json:"range"`
}

// ── run (design §4.1: the agent runs a command through the same submit
//
//	path a person uses, executed by the renderer — the backend never
//	writes to the PTY, design §2.1) ──────────────────────────────────────
const runStoppedMessage = "The person stopped this command. Do not retry it."

type runResult struct {
	SessionID string           `json:"sessionId"`
	EntryID   string           `json:"entryId"`
	ExitCode  *int             `json:"exitCode"`
	Status    string           `json:"status"`
	Stopped   bool             `json:"stopped"`
	Message   string           `json:"message,omitempty"`
	Total     int              `json:"total"`
	Window    readScreenWindow `json:"window"`
	Returned  readScreenWindow `json:"returned"`
	Text      string           `json:"text"`
	Truncated bool             `json:"truncated,omitempty"`
	Dropped   int64            `json:"dropped,omitempty"`
	Remaining int64            `json:"remaining,omitempty"`
	// Bounds is what this execution was actually held to, and whether the
	// call's own ask for a shorter silence bound was cut down to reach it
	// (nocx-6dzxq). Present whenever the transport stated them; absent for a
	// requester that arms no lease at all.
	Bounds *runBoundsResult `json:"bounds,omitempty"`
}

// runBoundsResult is the model-facing half of the lease's two ceilings. A
// clamp is REPORTED here rather than only in the sentence a fired bound
// produces: a model that learns its bound was cut only at the moment it
// fires has spent the whole run planning against a number nobody enforced.
type runBoundsResult struct {
	QuietSeconds     float64 `json:"quietSeconds"`
	WallClockSeconds float64 `json:"wallClockSeconds"`
	Clamped          bool    `json:"clamped,omitempty"`
	AskedSeconds     float64 `json:"askedSeconds,omitempty"`
}

// runResultStopped is the one interpretation of the renderer's explicit
// stop fact. It deliberately does not inspect exitCode: a command may exit
// 130 without anybody pressing Stop.
func runResultStopped(tool, out string) bool {
	if tool != "session.run" {
		return false
	}
	var result struct {
		Stopped bool `json:"stopped"`
	}
	return json.Unmarshal([]byte(out), &result) == nil && result.Stopped
}

// runBodyWire is this tool's consumer view of the resolved run body the
// requester returned: the entry id, the exit status, the block's frozen
// status vocabulary (success | failure | entered | unknown), the explicit
// person-stop fact, the output's total line count, the span of the window
// actually returned and its text.
// The wire vocabulary is owned by the transport's run kind validation; this
// decode reads the fields the window contract needs and never re-validates
// them.
type runBodyWire struct {
	EntryID  string `json:"entryId"`
	ExitCode *int   `json:"exitCode"`
	Status   string `json:"status"`
	Stopped  bool   `json:"stopped"`
	Total    int    `json:"total"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Text     string `json:"text"`
	// LeaseBounds is the BACKEND's addition to the renderer's answer, not
	// the renderer's: the transport joins the bounds it armed to the body it
	// received, because it is the only place that holds both.
	LeaseBounds *runBoundsResult `json:"leaseBounds,omitempty"`
}

// executeRun runs the run tool: the narrowed session capability (the
// grant's sessions) gates the call, and the renderer submits the command
// through the ordinary path and resolves with the completed block's facts.
// The capability check happens BEFORE the request — naming a session
// outside the grant is refused here and no broker request ever leaves
// (criterion 4, asserted by trying).
//
// caused is called with the entry id the RESOLUTION carried, once, as soon
// as it is known (nocx-h1l4o). It exists so the join between the command and
// the turn that ran it is made by the backend, from the id the renderer
// already answers with — the renderer sends no arrangement of its own, the
// same rule ledger.open states for paneId. It is a parameter rather than a
// second decode of this function's marshalled return, because the entry id
// is decoded exactly once, here, where the wire shape is owned. Nil for a
// caller that is not recording causes.
func executeRun(ctx context.Context, runner *agenttools.Runner, requester RendererRequester, args json.RawMessage, caused func(entryID string)) (string, error) {
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	var p struct {
		Command      string  `json:"command"`
		QuietSeconds float64 `json:"quietSeconds"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		// Unreachable through the middleware (validation precedes policy,
		// let alone execution); the direct-call seam still answers honestly.
		return "", fmt.Errorf("run: args: %w", unmarshalErr)
	}
	if p.Command == "" {
		return "", errors.New("run: an empty command is a bare newline, not an execution")
	}
	sessionID := runner.SessionID()
	if !runner.Allows(sessionID) {
		return "", fmt.Errorf("run: session %q is outside the run's grant — the request never reached the renderer", sessionID)
	}
	if requester == nil {
		return "", errors.New("run: no renderer requester is wired for this run")
	}
	// The call's OWN quiet bound, if it asked for one. It is an ask and not
	// a choice: the transport clamps it to the person's ceiling and says so
	// in the result (nocx-6dzxq). Nothing here compares it to anything —
	// there is exactly one clamp, and it is not in this package.
	ctx = WithRunQuietBound(ctx, secondsToDuration(p.QuietSeconds))
	// WHAT THE RENDERER IS ASKED TO SUBMIT (ALX-2867): the model's own text,
	// with git's pager turned off for this one execution. The refusal of a
	// command an agent cannot carry is NOT here — it is the kernel's first
	// PreCall (unsupportedInteraction), so no request of any kind can be made
	// for one, and this function never has to decide it twice.
	body, err := requester.RequestRun(ctx, sessionID, runCommandForRenderer(parseCanonicalInvocation(p.Command), p.Command))
	if err != nil {
		var leaseErr *RunLeaseError
		if errors.As(err, &leaseErr) && caused != nil && leaseErr.EntryID != "" {
			caused(leaseErr.EntryID)
		}
		// A PARKED run has a block on the person's screen already, so the
		// command→turn edge is written here too. It is the same fact for the
		// same reason as the lease-error case above; the only difference is
		// that this command has not finished yet.
		var stillRunning *RunStillRunningError
		if errors.As(err, &stillRunning) && caused != nil && stillRunning.EntryID != "" {
			caused(stillRunning.EntryID)
		}
		return "", err
	}
	var b runBodyWire
	if decodeErr := json.Unmarshal(body, &b); decodeErr != nil {
		return "", fmt.Errorf("run: resolved body: %w", decodeErr)
	}
	// The command exists now and is joined now — before the window is
	// checked, because a window this function refuses is a corrupt
	// resolution about a command that really ran, and a block with no place
	// in its turn is exactly what this closes.
	//
	// AN EMPTY ENTRY ID IS A REAL ANSWER: the store wrote no row for this
	// command (History is off, or the record was dropped), so there is
	// nothing to name and nothing to join. It used to be refused here, which
	// read the store's honest "no row" as a corrupt resolution and failed a
	// command that had already run — over a relation that is an arrangement
	// (nocx-9sqii). The id the renderer answers with is the STORE's, which
	// is the only id this join can be written against: the ledger's foreign
	// key refuses anything else.
	if caused != nil && b.EntryID != "" {
		caused(b.EntryID)
	}

	total := b.Total
	asked := readScreenWindow{Start: 0, End: total}
	if total < 0 || b.Start < 0 || b.End < b.Start || b.End > total {
		return "", fmt.Errorf("run: the renderer's window [%d,%d) is outside the block's [0,%d)", b.Start, b.End, total)
	}
	returned := readScreenWindow{Start: b.Start, End: b.End}
	text, returnedEnd := boundBlockText(b.Text, b.Start, b.End, bound.MaxBytes)
	returned.End = returnedEnd
	truncated := len(text) < len(b.Text)

	out := runResult{
		SessionID: sessionID,
		EntryID:   b.EntryID,
		ExitCode:  b.ExitCode,
		Status:    b.Status,
		Stopped:   b.Stopped,
		Message:   "",
		Total:     total,
		Window:    asked,
		Returned:  returned,
		Text:      text,
		Truncated: truncated,
	}
	if out.Stopped {
		out.Message = runStoppedMessage
	}
	if truncated {
		out.Dropped = int64(len(b.Text) - len(text))
		out.Remaining = out.Dropped
	}
	out.Bounds = b.LeaseBounds
	res, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("run: marshal result: %w", err)
	}
	return string(res), nil
}

// secondsToDuration reads a model-supplied number of seconds. A negative or
// absent value is "asked for nothing", never a bound of zero: a zero bound
// would mean "no silence at all is tolerated", which is not something the
// schema lets a call say and not something it could mean.
func secondsToDuration(seconds float64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds * float64(time.Second))
}

// ── wait (nocx-6dzxq: the continuation of a run whose quiet bound asked
//
//	the model — ADR-0020 decision 2's "renewable" clause) ────────────────

// runWaitResult is what a continuation hands back when the command finally
// ends: the ordinary run result. "keep waiting" that ends in the command
// completing is the SAME answer the first call would have given had it
// waited, deliberately — there is one shape for "this command finished",
// and a second one would be a second thing to teach the model.
//
// The "stop" decision has no successful shape at all: it produces the lease
// error the kernel turns into the terminated sentence, so a stopped command
// can never be read as a command that returned nothing.
func executeRunWait(ctx context.Context, watcher *agenttools.RunWatcher, requester RendererRequester, args json.RawMessage) (string, error) {
	bound, err := toolBound(ctx)
	if err != nil {
		return "", err
	}
	var p struct {
		RunID        string  `json:"runId"`
		Decision     string  `json:"decision"`
		QuietSeconds float64 `json:"quietSeconds"`
	}
	if unmarshalErr := json.Unmarshal(args, &p); unmarshalErr != nil {
		return "", fmt.Errorf("wait: args: %w", unmarshalErr)
	}
	if p.RunID == "" {
		return "", errors.New("wait: a continuation must name the run it is answering about")
	}
	var decision RunDecision
	switch p.Decision {
	case string(RunKeepWaiting):
		decision = RunKeepWaiting
	case string(RunStop):
		decision = RunStop
	default:
		return "", fmt.Errorf("wait: %q is not a decision about a waiting command", p.Decision)
	}
	sessionID := watcher.SessionID()
	if !watcher.Allows(sessionID) {
		return "", fmt.Errorf("wait: session %q is outside the run's grant — the request never reached the renderer", sessionID)
	}
	if requester == nil {
		return "", errors.New("wait: no renderer requester is wired for this run")
	}
	// The continuation seam is OPTIONAL on the requester: a requester that
	// arms no lease has nothing parked and says so, rather than every fake
	// in the tree growing a method with no answer.
	runWaiter, ok := requester.(RunWaiter)
	if !ok {
		return "", errors.New("wait: this run has no waiting command to continue")
	}
	ctx = WithRunQuietBound(ctx, secondsToDuration(p.QuietSeconds))
	ctx = WithRunWaitSession(ctx, sessionID)
	body, err := runWaiter.RequestRunWait(ctx, p.RunID, decision)
	if err != nil {
		return "", err
	}
	var b runBodyWire
	if decodeErr := json.Unmarshal(body, &b); decodeErr != nil {
		return "", fmt.Errorf("wait: resolved body: %w", decodeErr)
	}
	total := b.Total
	if total < 0 || b.Start < 0 || b.End < b.Start || b.End > total {
		return "", fmt.Errorf("wait: the renderer's window [%d,%d) is outside the block's [0,%d)", b.Start, b.End, total)
	}
	returned := readScreenWindow{Start: b.Start, End: b.End}
	text, returnedEnd := boundBlockText(b.Text, b.Start, b.End, bound.MaxBytes)
	returned.End = returnedEnd
	truncated := len(text) < len(b.Text)
	out := runResult{
		SessionID: sessionID,
		EntryID:   b.EntryID,
		ExitCode:  b.ExitCode,
		Status:    b.Status,
		Stopped:   b.Stopped,
		Total:     total,
		Window:    readScreenWindow{Start: 0, End: total},
		Returned:  returned,
		Text:      text,
		Truncated: truncated,
		Bounds:    b.LeaseBounds,
	}
	if out.Stopped {
		out.Message = runStoppedMessage
	}
	if truncated {
		out.Dropped = int64(len(b.Text) - len(text))
		out.Remaining = out.Dropped
	}
	res, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		return "", fmt.Errorf("wait: marshal result: %w", marshalErr)
	}
	return string(res), nil
}
