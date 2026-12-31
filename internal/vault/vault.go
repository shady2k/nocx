package vault

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/operation/catalog"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/sudoask"
)

// State models the vault lifecycle.
type State int

const (
	// StateUninitialized means no key material exists — Setup is required.
	StateUninitialized State = iota
	// StateSealed means the root key is not in memory.
	StateSealed
	// StateUnsealed means the root key is in memory and operations are permitted.
	StateUnsealed
)

var stateNames = map[State]string{
	StateUninitialized: "uninitialized",
	StateSealed:        "sealed",
	StateUnsealed:      "unsealed",
}

func (s State) String() string { return stateNames[s] }

// SetupRequest carries the parameters for first-time initialization.
type SetupRequest struct {
	// Passphrase is the master passphrase. Required: Setup refuses an empty
	// one rather than falling back to anything (ADR-0050 step 1).
	Passphrase string
}

// SetupResult reports the outcome of initialization.
type SetupResult struct {
	// RecoveryCode is the second way into the vault, shown to the person
	// once and never stored anywhere nocx can read. Every successful Setup
	// returns one.
	RecoveryCode string
}

// UnsealRequest carries the means by which the caller wants to unseal.
type UnsealRequest struct {
	Passphrase   string
	RecoveryCode string
}

type autoSealTimer interface {
	Stop() bool
	Chan() <-chan time.Time
}

type realAutoSealTimer struct{ timer *time.Timer }

func (t realAutoSealTimer) Stop() bool               { return t.timer.Stop() }
func (t realAutoSealTimer) Chan() <-chan time.Time   { return t.timer.C }
func newAutoSealTimer(d time.Duration) autoSealTimer { return realAutoSealTimer{time.NewTimer(d)} }

// Vault owns the seal lifecycle, generation counter, provider routing and the
// credential.SecretStore interface. It serialises mutations with a single
// mutex (spec §4.5) but releases it before calling any provider method, then
// re-acquires it to record the outcome (ADR-0011 §4).
type Vault struct {
	importMu        sync.Mutex
	importCommitted ImportCommitCheck

	mu           sync.Mutex
	gen          uint64 // incremented on each Seal
	store        storage.DocumentStore
	reg          *Registry
	doc          Document
	rootKey      []byte // nil when sealed
	logger       *slog.Logger
	initializing bool // guards concurrent Setup (defect 7)

	autoSealWake chan struct{} // buffered(1), wakes the auto-seal goroutine
	autoSealQuit chan struct{} // closed by Close to stop the goroutine
	// autoSealWG is the other end of the goroutine's lifetime: New adds to it
	// before starting the loop and Close waits on it. A WaitGroup rather than a
	// "done" channel because its zero value is already the truth about a Vault
	// that never started one — Wait returns — where a nil channel would park
	// the caller forever, and the goroutine is what Close exists to own.
	autoSealWG           sync.WaitGroup
	closeOnce            sync.Once
	autoSealEpoch        uint64                  // incremented on each Activity/SetAutoSeal
	autoSealDurationFn   func(int) time.Duration // minutes→duration; overridden by tests
	autoSealTimerFactory func(time.Duration) autoSealTimer

	// unlockReq carries a sealed vault's raise-unlock prompt to a renderer.
	// nil until the composition root attaches it (unlock.go); a vault without
	// one answers a sealed call with ErrVaultSealed, exactly as it always has.
	unlockReq UnlockRequester
	// unlockPending is non-nil while one unlock ask is outstanding. It is the
	// state "I am sealed and one unlock is already pending" — the whole point
	// of the coalescing seam: every caller that finds it non-nil joins the
	// ask instead of raising a second (unlock.go).
	unlockPending *unlockPrompt
	// onUnsealed is invoked outside v.mu after Unseal commits the unsealed
	// state (nocx-6ouza).
	onUnsealed func()
	// beforeResolve runs immediately before an unlock prompt's answer is
	// handed to its waiters. It is the one instant at which "no waiter is
	// ever released while this prompt is still the pending one" can be
	// falsified, so it is where the test asserts it — the alternative is
	// racing the scheduler with two real requests and calling a green run
	// proof. Nothing outside this package's tests sets it; it is nil in
	// every shipped build.
	beforeResolve func()
	// promptCtx is the vault-owned lifetime of every unlock ask: cancelled by
	// Close, so a renderer that vanished mid-prompt cannot keep an ask (and
	// its waiters) alive past the vault's own end.
	promptCtx    context.Context
	promptCancel context.CancelFunc

	// clients is how many clients are attached, as last reported by the
	// transport (presence.go). It is the ONE fact the seal-on-last-detach
	// policy and the suspend-until-somebody-returns wait both read, so the
	// two can never disagree about whether there is anybody to ask.
	clients int
	// clientsKnown records that presence is being REPORTED at all. Its zero
	// value is what a vault built without a transport holds, and there
	// "clients == 0" means "nobody has said", not "nobody is attached" — a
	// vault that suspended on it would hang every caller in every package
	// that constructs a vault of its own.
	clientsKnown bool
	// clientWait is closed when the count goes from zero to non-zero, and
	// replaced by nil so the next suspension makes a fresh one. nil means
	// nothing is suspended.
	clientWait chan struct{}
	// unlockSuspension is the ceiling on how long one operation waits for a
	// client to come back. Zero means DefaultUnlockSuspension; only tests
	// set it (SetUnlockSuspension).
	unlockSuspension time.Duration
	// unlockAttempt cancels the ask currently on the wire — one ATTEMPT at
	// the outstanding prompt, not the prompt itself. Set while
	// UnlockRequester.RequestUnlock is in flight; called when the ask can no
	// longer be answered, which is either that the last client detached (a
	// notification broadcast to connections that no longer exist can never be
	// answered) or that another path unsealed the vault under it (the
	// question the prompt was asking has been answered).
	unlockAttempt context.CancelFunc
	// unlockAttemptAbandoned records that the cancellation above was ours
	// rather than the caller's, so the raise loop suspends and re-raises
	// instead of reporting a cancelled context to every waiter. "Ours" covers
	// both reasons an ask is ended: presence, and the question having been
	// answered elsewhere. The loop reads the vault's state before it raises
	// either way, so the flag says only that the cancellation was not an
	// answer.
	unlockAttemptAbandoned bool
	// detachWindow is how long the client count must STAY zero before the
	// detach is read as a departure (presence.go). New sets it to
	// DefaultDetachWindow; SetDetachWindow replaces it, and zero means
	// "confirm immediately", which is what the tests that are about the seal
	// rather than about the observation use.
	detachWindow time.Duration
	// presenceEpoch is bumped on every presence report. An armed departure
	// captures it and confirms only if it is unchanged, which is how "the
	// count is still zero because nobody came back" is told from "the count
	// is zero again after somebody came and went" — the second departure
	// arms its own.
	presenceEpoch uint64
	// departureSettled runs when an armed departure's window elapses, with
	// whether it was confirmed. It is the only observable an assertion of
	// "this was NOT a departure" can wait on — the alternative is sleeping
	// longer than the window and calling a green run proof. Nothing outside
	// this package's tests sets it; it is nil in every shipped build.
	departureSettled func(confirmed bool)
}

// New loads the vault document, decides the initial state, and runs
// Reconcile once before returning. A vault that starts serving without
// reconciling can hand out a reference the journal was about to retire.
// Reconciliation failures are logged but do not block construction.
func New(docs storage.DocumentStore, reg *Registry, logger *slog.Logger, options ...Option) (*Vault, error) {
	doc, found, err := loadDocument(docs)
	if err != nil {
		return nil, err
	}
	v := &Vault{
		store:                docs,
		reg:                  reg,
		doc:                  doc,
		logger:               logger,
		autoSealWake:         make(chan struct{}, 1),
		autoSealQuit:         make(chan struct{}),
		autoSealDurationFn:   defaultAutoSealDuration,
		autoSealTimerFactory: newAutoSealTimer,
		detachWindow:         DefaultDetachWindow,
	}
	for _, option := range options {
		option(v)
	}
	v.promptCtx, v.promptCancel = context.WithCancel(context.Background())
	if found {
		// Reconcile before returning — provider calls happen here, outside any
		// vault lock (this is construction, no lock to hold).
		blocked := Reconcile(context.Background(), &v.doc, reg)
		for _, e := range blocked {
			logger.Warn("reconciliation blocked", "entry", e.String())
		}
		if err := saveDocument(docs, v.doc); err != nil {
			return nil, fmt.Errorf("save after reconcile: %w", err)
		}
		v.recoverPendingImport(context.Background())
	}

	if !found {
		// Fresh vaults default to 15-minute auto-seal timeout.
		v.doc.AutoSealMinutes = defaultAutoSealMinutes
	}

	// Start auto-seal goroutine after all initialization succeeds so a
	// construction error does not leak it. The Add pairs with the Done the
	// loop defers, and with the Wait in Close.
	v.autoSealWG.Add(1)
	go v.autoSealLoop()

	return v, nil
}

// State returns the current vault lifecycle state.
func (v *Vault) State() State {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.stateLocked()
}

func (v *Vault) stateLocked() State {
	if v.doc.Instance == "" {
		return StateUninitialized
	}
	if v.rootKey == nil {
		return StateSealed
	}
	return StateUnsealed
}

// Setup initialises the vault for the first time.
//
// A passphrase is required. Setup mints a root key, wraps it into a
// passphrase envelope and separately into a recovery envelope, and returns
// the recovery code once — there is no mode in which the root key is
// obtainable without one of the two (ADR-0050 step 1).
//
// It used to have a second mode. With an empty passphrase and a ready system
// provider, it put the root key itself in the OS keystore and minted neither
// envelope, so the machine that lost that item had lost the vault. Measured
// on macOS on 2026-08-29: the item's read ACL carries no trusted-application
// list, so its trusted application is /usr/bin/security — the general-purpose
// CLI nocx reaches the keystore through — and any process under the same
// login read the root key with one command, without the passphrase and
// without the vault being unsealed. That is the documented T4 threat, which
// the vault does not defend; what the ADR removed is the mode whose ONLY
// protection was T4 being out of scope.
//
// Setup therefore writes nothing to the keystore on any path. The system
// provider remains a store for individual secrets a person creates —
// ADR-0050 considered removing it and declined.
//
// # Exclusion and the commit-point interval
//
// Initialisation owns its own exclusion: the first caller to take the
// document lock observes StateUninitialized and marks the vault
// initializing; every concurrent Setup then fails with "vault is already
// initialized" without minting anything — the losing call can never
// observe the same state the winner did, and can never leave an orphan key
// or metadata behind, because it fails before it mints.
//
// The commit point is the document write (saveDocument). The invariant has
// two ends: BEFORE that write, a failure (a provider that refuses to unlock,
// a cancelled context observed by a provider call) rolls the in-memory
// document and any half-initialised providers back and returns an error —
// the vault is left StateUninitialized, exactly where it started, and
// nothing has been handed to any provider to clean up, because the only
// thing Setup ever handed one was the OS-held root key. FROM that write ON,
// Setup performs no further failing work and no provider calls: it returns
// success, and a context cancelled after the commit point cannot abandon
// half-applied state, because the operation has already completed. The
// closing event of the interval is Setup's return.
//
// The exclusion is in-memory and per-instance: two Vault instances over the
// same store are outside its scope (the composition root wires exactly one).
func (v *Vault) Setup(ctx context.Context, req SetupRequest) (SetupResult, error) {
	v.mu.Lock()
	if v.stateLocked() != StateUninitialized || v.initializing {
		v.mu.Unlock()
		return SetupResult{}, errors.New("vault is already initialized")
	}
	v.initializing = true
	v.mu.Unlock()

	// --- clean up initializing on error, and on success too ---
	var setupOK bool
	defer func() {
		if !setupOK {
			v.mu.Lock()
			v.initializing = false
			v.mu.Unlock()
		}
	}()

	// --- a passphrase, or nothing ---
	//
	// Refused before anything is minted, so the vault a caller comes back to
	// is the one it started with rather than a half-made one.
	if req.Passphrase == "" {
		return SetupResult{}, errors.New("a passphrase is required to set up the vault")
	}

	// A cancelled context is refused here, before anything is minted.
	//
	// Setup used to discover cancellation through the system provider's Put —
	// the one provider call it made before its commit point — and that call
	// went with the OS-held key. Without this check the property would have
	// gone with it silently: a Setup whose caller had already given up would
	// run to completion and write a document. The check is what keeps
	// "cancellation before the commit point changes nothing" true for a
	// reason rather than by accident.
	if err := ctx.Err(); err != nil {
		return SetupResult{}, err
	}

	// System readiness is probed HERE, before the document lock, because a
	// provider is never called while that lock is held (ADR-0011 §4). It also
	// has to be probed at all: the registry answers whether a provider is
	// REGISTERED, and app.go registers the system provider on every platform,
	// so "registered" is true on machines with no Secret Service at all. It no
	// longer decides whether setup can proceed — only which store the vault's
	// secrets go to by default, below.
	sysReady := false
	if sys, sysOK := v.reg.Get(ProviderSystem); sysOK {
		sysReady = sys.Status(ctx).Ready
	}

	// --- mint root key ---
	root, err := newRootKey()
	if err != nil {
		return SetupResult{}, fmt.Errorf("mint root key: %w", err)
	}

	// --- generate instance id ---
	var instBuf [16]byte
	if _, rerr := rand.Read(instBuf[:]); rerr != nil {
		return SetupResult{}, fmt.Errorf("instance id: %w", rerr)
	}
	instance := hex.EncodeToString(instBuf[:])

	var result SetupResult

	v.mu.Lock()
	origDoc := v.doc // save for rollback on provider-init failure
	v.doc.Instance = instance

	sysProv, _ := v.reg.Writable(ProviderSystem)

	// Wrap the root key into the passphrase envelope and, separately, into a
	// recovery envelope. Both, always: the recovery code is the only thing
	// that survives a forgotten passphrase, and the passphrase is the only
	// thing that survives a lost recovery code.
	e, err := wrapWithPassphrase(root, req.Passphrase, defaultKDFParams())
	if err != nil {
		for i := range len(root) {
			root[i] = 0
		}
		v.doc = origDoc
		v.initializing = false
		v.mu.Unlock()
		return SetupResult{}, fmt.Errorf("wrap passphrase: %w", err)
	}
	v.doc.Passphrase = &e

	// Generate a recovery code wrapping THE EXISTING root key.
	// NOT newRecoveryCode, which mints a new root along with the code.
	var raw [16]byte
	if _, rerr := rand.Read(raw[:]); rerr != nil {
		for i := range len(root) {
			root[i] = 0
		}
		v.doc = origDoc
		v.initializing = false
		v.mu.Unlock()
		return SetupResult{}, fmt.Errorf("generate recovery code: %w", rerr)
	}
	code := crockfordEncode(raw[:])
	recEnv, err := wrapWithPassphrase(root, code, defaultKDFParams())
	if err != nil {
		for i := range len(root) {
			root[i] = 0
		}
		v.doc = origDoc
		v.initializing = false
		v.mu.Unlock()
		return SetupResult{}, fmt.Errorf("wrap recovery: %w", err)
	}
	v.doc.Recovery = &recEnv
	result.RecoveryCode = code

	// Set default provider.
	//
	// Readiness, not mere registration. Choosing the system provider because it
	// exists sends every secret to a keychain that is not there: on any machine
	// without a Secret Service, passphrase setup succeeded and then the first
	// password save failed with "provider system unavailable (no-service)".
	// Nothing caught it, because the only double for a provider reported itself
	// ready unconditionally.
	if sysProv != nil && sysReady {
		v.doc.DefaultProvider = ProviderSystem
	} else {
		v.doc.DefaultProvider = ProviderFile
	}

	// Snapshot state and release lock before provider init/unlock calls.
	// ADR-0011 §4: never call a provider while holding the document lock.
	providers := make([]Provider, len(v.reg.List()))
	copy(providers, v.reg.List())
	instanceID := v.doc.Instance
	v.rootKey = root
	v.mu.Unlock()

	// Track lockable providers for rollback on failure (defect 3 pattern).
	type lockable interface{ Lock() }
	unlocked := make([]lockable, 0, len(providers))

	// Initialise file providers outside lock: SetInstanceID, then Unlock (sets
	// rootKey), then NewDataKey (needs rootKey from Unlock).
	// Propagate failures so we don't return an unsealed vault with a locked
	// provider (matches Unseal's error handling).
	for _, p := range providers {
		if dkc, ok := p.(dataKeyCreator); ok {
			dkc.SetInstanceID(instanceID)
		}
		if u, ok := p.(unlocker); ok {
			if err := u.Unlock(root); err != nil {
				// Roll back: re-lock any providers already unlocked.
				for i := range len(root) {
					root[i] = 0
				}
				v.mu.Lock()
				v.rootKey = nil
				v.doc = origDoc
				v.initializing = false
				rollback := make([]lockable, len(unlocked))
				copy(rollback, unlocked)
				v.mu.Unlock()
				for _, lk := range rollback {
					lk.Lock()
				}
				return SetupResult{}, fmt.Errorf("unlock provider %s: %w", p.ID(), err)
			}
			if lk, ok := p.(locker); ok {
				unlocked = append(unlocked, lk)
			}
		}
	}
	for _, p := range providers {
		if dkc, ok := p.(dataKeyCreator); ok {
			if _, err := dkc.NewDataKey(); err != nil {
				// Roll back: re-lock any providers already unlocked.
				for i := range len(root) {
					root[i] = 0
				}
				v.mu.Lock()
				v.rootKey = nil
				v.doc = origDoc
				v.initializing = false
				rollback := make([]lockable, len(unlocked))
				copy(rollback, unlocked)
				v.mu.Unlock()
				for _, lk := range rollback {
					lk.Lock()
				}
				return SetupResult{}, fmt.Errorf("new data key for %s: %w", p.ID(), err)
			}
		}
	}

	// --- save document AFTER successful provider init (defect 5 fix) ---
	v.mu.Lock()
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.mu.Unlock()
		// Wipe root bytes and re-lock providers before returning.
		for i := range len(root) {
			root[i] = 0
		}
		v.mu.Lock()
		v.rootKey = nil
		v.doc = origDoc
		v.initializing = false
		rollback := make([]lockable, len(unlocked))
		copy(rollback, unlocked)
		v.mu.Unlock()
		for _, lk := range rollback {
			lk.Lock()
		}
		return SetupResult{}, fmt.Errorf("save document: %w", saveErr)
	}
	v.initializing = false
	setupOK = true
	// Increment epoch so a stale auto-seal timer (armed before setup) will not
	// fire and immediately re-seal the freshly initialized vault.
	v.autoSealEpoch++
	v.mu.Unlock()

	v.wakeAutoSeal()
	v.logger.Info(
		"vault initialized",
		"state", "unsealed",
		"defaultProvider", v.doc.DefaultProvider,
	)

	return result, nil
}

// Unseal recovers the root key using the requested means and unlocks the
// file provider. Returns ErrUnsealFailed when the passphrase or the recovery
// code cannot be used.
//
// There were three means and there are two. The OS-held key is gone with the
// silent setup that minted it (ADR-0050 step 1): no vault holds one, so a
// means that reads one could only ever fail.
func (v *Vault) Unseal(ctx context.Context, req UnsealRequest) error {
	v.mu.Lock()
	switch v.stateLocked() {
	case StateUninitialized:
		v.mu.Unlock()
		return ErrVaultUninitialized
	case StateUnsealed:
		v.mu.Unlock()
		return nil // idempotent
	}
	v.mu.Unlock() // release for provider calls

	t0 := time.Now()

	var root []byte
	var err error

	switch {
	case req.Passphrase != "":
		root, err = v.unsealWithPassphrase(req.Passphrase)
	case req.RecoveryCode != "":
		root, err = v.unsealWithRecoveryCode(req.RecoveryCode)
	default:
		return ErrUnsealFailed
	}

	if err != nil {
		v.logger.Warn("unseal failed", "error", err, "duration", time.Since(t0))
		return err
	}

	v.mu.Lock()

	// Guard: vault may have been unsealed by a concurrent caller.
	if v.rootKey != nil {
		v.mu.Unlock()
		return nil
	}

	gen := v.gen

	// Snapshot providers and set rootKey, then release lock before calling
	// provider methods (ADR-0011 §4).
	providers := make([]Provider, len(v.reg.List()))
	copy(providers, v.reg.List())
	v.rootKey = root
	v.mu.Unlock()

	// Track lockable providers that we unlock, for rollback on error or race.
	type lockable interface{ Lock() }
	unlocked := make([]lockable, 0, len(providers))

	// Unlock any provider that needs the root key (file provider).
	for _, p := range providers {
		if u, ok := p.(unlocker); ok {
			if err := u.Unlock(root); err != nil {
				// Unlock failed — wipe candidate root bytes, re-lock any we
				// already unlocked, wipe rootKey, and return sealed.
				for i := range len(root) {
					root[i] = 0
				}
				v.mu.Lock()
				v.rootKey = nil
				rollback := make([]lockable, len(unlocked))
				copy(rollback, unlocked)
				v.mu.Unlock()
				for _, lk := range rollback {
					lk.Lock()
				}
				v.logger.Warn("unseal failed", "error", err, "duration", time.Since(t0))
				return fmt.Errorf("unlock provider %s: %w", p.ID(), err)
			}
			if lk, ok := p.(locker); ok {
				unlocked = append(unlocked, lk)
			}
		}
	}
	// Re-acquire lock and check that no Seal happened during our Unlock calls.
	v.mu.Lock()
	if v.gen != gen || v.rootKey == nil {
		// Concurrent Seal: re-lock providers we just unlocked,
		// wipe the root key, and fail the unseal.
		for i := range len(root) {
			root[i] = 0
		}
		v.rootKey = nil
		rollback := make([]lockable, len(unlocked))
		copy(rollback, unlocked)
		v.mu.Unlock()
		for _, lk := range rollback {
			lk.Lock()
		}
		v.logger.Warn("unseal rejected by concurrent seal", "duration", time.Since(t0))
		return ErrVaultSealed
	}
	// Increment epoch so a stale auto-seal timer (armed before this unseal)
	// will not fire and immediately re-seal.
	v.autoSealEpoch++
	// An ask that is on its way to a person is retired here: this unseal IS
	// the answer to the question that prompt was asking, and a dialog whose
	// question has been answered must not stay up asking it. The cancel runs
	// outside the lock, and it is recorded as OURS so the raise loop re-reads
	// the state and releases every joined waiter with nil rather than with a
	// cancelled context (unlock.go, nocx-1ebrs.7).
	retireAsk := v.retireUnlockAskLocked()
	onUnsealed := v.onUnsealed
	v.mu.Unlock()

	if retireAsk != nil {
		retireAsk()
	}

	v.wakeAutoSeal()
	v.logger.Info("vault unsealed", "duration", time.Since(t0))
	v.recoverPendingImport(ctx)
	if onUnsealed != nil {
		onUnsealed()
	}
	return nil
}

// SetOnUnsealed registers a callback invoked after Unseal commits the unsealed
// state. The callback runs outside the vault mutex so it may read Vault state
// or kick off background reconciliation without deadlocking (nocx-6ouza).
func (v *Vault) SetOnUnsealed(fn func()) {
	v.mu.Lock()
	v.onUnsealed = fn
	v.mu.Unlock()
}

func (v *Vault) unsealWithPassphrase(pass string) ([]byte, error) {
	// An initialized vault always has this envelope (ADR-0050 step 1: there is
	// no setup that does not mint one). The check stays as a nil guard on that
	// invariant rather than as a mode, so a document that violates it is
	// refused instead of dereferenced.
	if v.doc.Passphrase == nil {
		return nil, fmt.Errorf("%w: no passphrase envelope", ErrUnsealFailed)
	}
	root, err := unwrapWithPassphrase(*v.doc.Passphrase, pass)
	if err != nil {
		return nil, err // already ErrUnsealFailed
	}
	return root, nil
}

func (v *Vault) unsealWithRecoveryCode(code string) ([]byte, error) {
	if v.doc.Recovery == nil {
		return nil, fmt.Errorf("%w: no recovery envelope", ErrUnsealFailed)
	}
	root, err := unwrapWithPassphrase(*v.doc.Recovery, code)
	if err != nil {
		return nil, err // already ErrUnsealFailed
	}
	return root, nil
}

// Seal transitions the vault to sealed state: the root key is wiped from
// memory, any lockable provider is locked, and the generation counter is
// incremented. Operations in flight that complete after Seal will have their
// results rejected.
func (v *Vault) Seal() {
	v.mu.Lock()

	// Already sealed is idempotent.
	if v.rootKey == nil {
		v.mu.Unlock()
		return
	}

	v.gen++
	for i := range len(v.rootKey) {
		v.rootKey[i] = 0
	}
	v.rootKey = nil

	// Snapshot lockable providers and release lock before calling Lock()
	// on them (ADR-0011 §4).
	providers := make([]Provider, len(v.reg.List()))
	copy(providers, v.reg.List())
	gen := v.gen
	v.mu.Unlock()

	// Wake auto-seal goroutine so it stops the timer — the vault is no longer
	// unsealed. The goroutine reads fresh state under the lock, so this is safe
	// to call after releasing v.mu.
	v.wakeAutoSeal()

	for _, p := range providers {
		if lk, ok := p.(locker); ok {
			lk.Lock()
		}
	}

	v.logger.Info("vault sealed", "generation", gen)
}

// defaultAutoSealMinutes is the factory default for newly initialized vaults.
const defaultAutoSealMinutes = 15

// defaultAutoSealDuration converts minutes to a timer duration. Tests override
// this via Vault.autoSealDurationFn to use sub-minute intervals.
func defaultAutoSealDuration(minutes int) time.Duration {
	return time.Duration(minutes) * time.Minute
}

// validateAutoSealMinutes returns an error when minutes is not one of the
// accepted values (0 = off, 5, 15, 30, 60).
func validateAutoSealMinutes(minutes int) error {
	switch minutes {
	case 0, 5, 15, 30, 60:
		return nil
	default:
		return fmt.Errorf("auto-seal minutes must be 0 (off), 5, 15, 30, or 60; got %d", minutes)
	}
}

// Activity reports user activity (keyboard, mouse, UI actions) to reset the
// idle auto-seal timer. This is an explicit signal from the frontend — it is
// never inferred from terminal output, background jobs, network events, or
// incoming WebSocket messages.
func (v *Vault) Activity() {
	v.mu.Lock()
	v.autoSealEpoch++
	v.mu.Unlock()
	v.wakeAutoSeal()
}

// SetAutoSeal configures the idle auto-seal timeout and persists it. Accepted
// values: 0 (off), 5, 15, 30, 60. When the vault is unsealed the timer is
// armed immediately with the new interval.
func (v *Vault) SetAutoSeal(ctx context.Context, minutes int) error {
	if err := validateAutoSealMinutes(minutes); err != nil {
		return err
	}

	v.mu.Lock()
	oldMins := v.doc.AutoSealMinutes
	oldEpoch := v.autoSealEpoch
	v.doc.AutoSealMinutes = minutes
	v.autoSealEpoch++
	if err := saveDocument(v.store, v.doc); err != nil {
		v.doc.AutoSealMinutes = oldMins
		v.autoSealEpoch = oldEpoch
		v.mu.Unlock()
		return fmt.Errorf("save auto-seal setting: %w", err)
	}
	v.mu.Unlock()

	v.wakeAutoSeal()
	return nil
}

// wakeAutoSeal wakes the auto-seal goroutine so it re-reads vault state and
// arms or stops the timer accordingly. Non-blocking: a goroutine already
// processing a previous wake will pick up the latest state when it loops.
func (v *Vault) wakeAutoSeal() {
	select {
	case v.autoSealWake <- struct{}{}:
	default:
	}
}

// Close stops the auto-seal goroutine and seals the vault.
// It waits for that goroutine to exit before returning.
//
// It is safe to call more than once and safe to call on a vault that was never
// unsealed. Owning the goroutine's lifetime is the point: without it every
// Vault leaks one for the life of the process, which is invisible with the one
// vault an app builds and is dozens in a test binary, each holding its Vault
// alive. Sealing on the way out is not decoration either — Close is what runs
// at shutdown, and leaving the root key in a live heap afterwards would undo
// the reason the seal lifecycle exists.
func (v *Vault) Close() {
	v.closeOnce.Do(func() {
		close(v.autoSealQuit)
		// Cancel any outstanding unlock ask. The ask's own goroutine observes
		// the cancellation, resolves every waiter with context.Canceled and
		// clears v.unlockPending — so Close releases waiters and drops the
		// transport's pending ask instead of leaving both alive past the
		// vault's end.
		if v.promptCancel != nil {
			v.promptCancel()
		}
	})
	v.Seal()
	v.autoSealWG.Wait()
}

// autoSealLoop is the background goroutine that manages the auto-seal timer.
// It runs until Close.
//
// On each wake event it re-reads vault state under the lock and arms or stops
// the timer. When the timer fires it checks whether the epoch and generation
// are unchanged before calling Seal — ensuring an activity or configuration
// change that arrives near-simultaneously with an expiry wins.
func (v *Vault) autoSealLoop() {
	defer v.autoSealWG.Done()

	var t autoSealTimer
	var c <-chan time.Time
	var armEpoch uint64

	for {
		select {
		case <-v.autoSealQuit:
			if t != nil {
				t.Stop()
			}
			return

		case <-v.autoSealWake:
			if t != nil {
				t.Stop()
				t, c = nil, nil
			}

			v.mu.Lock()
			mins := v.doc.AutoSealMinutes
			durFn := v.autoSealDurationFn
			timerFactory := v.autoSealTimerFactory
			isSealed := v.rootKey == nil
			armEpoch = v.autoSealEpoch
			v.mu.Unlock()

			if !isSealed && mins > 0 {
				t = timerFactory(durFn(mins))
				c = t.Chan()
			}

		case <-c:
			c = nil

			v.mu.Lock()
			isSealed := v.rootKey == nil
			epoch := v.autoSealEpoch
			v.mu.Unlock()

			if !isSealed && epoch == armEpoch {
				// Owner: the vault's auto-seal loop, which ends at
				// autoSealQuit. Closing event: Seal returns and this scope
				// settles; the wait BEFORE the timer is not part of the
				// operation and is not timed.
				scope := catalog.BeginInternal(context.Background(), catalog.OpInternalVaultAutoSeal)
				v.Seal()
				scope.Complete()
			}
		}
	}
}

// ChangePassphraseRequest carries the current authentication factor and the
// new passphrase for vault.ChangePassphrase.
type ChangePassphraseRequest struct {
	OldPassphrase string `json:"oldPassphrase,omitempty"`
	RecoveryCode  string `json:"recoveryCode,omitempty"`
	NewPassphrase string `json:"newPassphrase"`
}

// RegenerateRequest carries the passphrase for vault.RegenerateRecovery.
type RegenerateRequest struct {
	Passphrase string `json:"passphrase"`
}

// ChangePassphrase replaces the passphrase envelope. It requires the old
// passphrase or a recovery code (the OS-held key alone is not sufficient):
// a factor that only unlocks must not be able to replace the factor that
// recovers. Unsealing is temporary; rotating is not.
//
// The root key is unwrapped from the existing envelope with the old factor
// and rewrapped with the new passphrase. No secrets are re-encrypted
// (spec §5.1). The operation works sealed because it touches only envelopes
// in the document — no provider call is needed.
func (v *Vault) ChangePassphrase(ctx context.Context, req ChangePassphraseRequest) error {
	v.mu.Lock()
	if v.stateLocked() == StateUninitialized {
		v.mu.Unlock()
		return ErrVaultUninitialized
	}
	// An initialized vault always has this envelope (ADR-0050 step 1: there is
	// no setup that does not mint one). The check stays as a nil guard on that
	// invariant rather than as a mode, so a document that violates it is
	// refused instead of dereferenced.
	if v.doc.Passphrase == nil {
		v.mu.Unlock()
		return fmt.Errorf("no passphrase envelope: %w", ErrUnsealFailed)
	}
	if req.NewPassphrase == "" {
		v.mu.Unlock()
		return fmt.Errorf("new passphrase must not be empty")
	}
	if req.OldPassphrase == "" && req.RecoveryCode == "" {
		v.mu.Unlock()
		return fmt.Errorf("old passphrase or recovery code required")
	}
	// Snapshot envelopes under lock. The root key is extracted from the
	// envelope itself — we never read v.rootKey outside the lock.
	oldPassEnv := *v.doc.Passphrase
	var recovEnv *Envelope
	if v.doc.Recovery != nil {
		r := *v.doc.Recovery
		recovEnv = &r
	}
	gen := v.gen
	v.mu.Unlock()

	// Authenticate using one factor and extract the root key from the envelope.
	var root []byte
	var authErr error
	if req.OldPassphrase != "" {
		root, authErr = unwrapWithPassphrase(oldPassEnv, req.OldPassphrase)
	} else {
		if recovEnv == nil {
			return fmt.Errorf("%w: no recovery envelope", ErrUnsealFailed)
		}
		root, authErr = unwrapWithPassphrase(*recovEnv, req.RecoveryCode)
	}
	if authErr != nil {
		return authErr // already ErrUnsealFailed
	}
	// Wipe root bytes on every return path from here.
	defer func() {
		for i := range len(root) {
			root[i] = 0
		}
	}()

	// Auth passed — wrap the root key with the new passphrase.
	newEnv, err := wrapWithPassphrase(root, req.NewPassphrase, defaultKDFParams())
	if err != nil {
		return fmt.Errorf("wrap new passphrase: %w", err)
	}

	v.mu.Lock()
	// Guard: if the vault was sealed and re-initialized, gen changed.
	if v.gen != gen {
		v.mu.Unlock()
		return ErrVaultSealed
	}
	oldDocEnv := v.doc.Passphrase // save for rollback
	v.doc.Passphrase = &newEnv
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.doc.Passphrase = oldDocEnv // restore
		v.mu.Unlock()
		return fmt.Errorf("save document: %w", saveErr)
	}
	v.mu.Unlock()

	return nil
}

// RegenerateRecovery replaces the recovery code envelope. It requires the
// current passphrase (the OS-held key alone is not sufficient): reissuing
// the recovery code must not be possible without the passphrase.
//
// The root key is unwrapped from the passphrase envelope, then wrapped with
// a freshly generated recovery code. A new root key is NOT minted —
// newRecoveryCode would do that, which is wrong here.
func (v *Vault) RegenerateRecovery(ctx context.Context, req RegenerateRequest) (string, error) {
	v.mu.Lock()
	if v.stateLocked() == StateUninitialized {
		v.mu.Unlock()
		return "", ErrVaultUninitialized
	}
	// An initialized vault always has this envelope (ADR-0050 step 1: there is
	// no setup that does not mint one). The check stays as a nil guard on that
	// invariant rather than as a mode, so a document that violates it is
	// refused instead of dereferenced.
	if v.doc.Passphrase == nil {
		v.mu.Unlock()
		return "", fmt.Errorf("no passphrase envelope: %w", ErrUnsealFailed)
	}
	if req.Passphrase == "" {
		v.mu.Unlock()
		return "", fmt.Errorf("passphrase required")
	}
	passEnv := *v.doc.Passphrase
	gen := v.gen
	v.mu.Unlock()

	// Verify passphrase and extract root key.
	root, err := unwrapWithPassphrase(passEnv, req.Passphrase)
	if err != nil {
		return "", err // already ErrUnsealFailed
	}
	// Wipe root bytes on every return path from here.
	defer func() {
		for i := range len(root) {
			root[i] = 0
		}
	}()

	// Generate a fresh recovery code wrapping THE EXISTING root key.
	// Match newRecoveryCode's format: 16 random bytes → Crockford base32.
	var raw [16]byte
	if _, rerr := rand.Read(raw[:]); rerr != nil {
		return "", fmt.Errorf("recovery code: %w", rerr)
	}
	code := crockfordEncode(raw[:])

	env, err := wrapWithPassphrase(root, code, defaultKDFParams())
	if err != nil {
		return "", fmt.Errorf("wrap recovery: %w", err)
	}

	v.mu.Lock()
	if v.gen != gen {
		v.mu.Unlock()
		return "", ErrVaultSealed
	}
	oldRecovery := v.doc.Recovery
	v.doc.Recovery = &env
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.doc.Recovery = oldRecovery // restore
		v.mu.Unlock()
		return "", fmt.Errorf("save document: %w", saveErr)
	}
	v.mu.Unlock()

	return code, nil
}

// SetDefaultProvider changes the default provider for new secrets. Existing
// references are immutable — the provider is encoded in the reference itself
// (sec:v1:<provider>:<32hex>), so nothing can migrate without minting a new
// reference (spec §4.1). Only registered, writable providers are accepted.
func (v *Vault) SetDefaultProvider(ctx context.Context, p ProviderID) error {
	v.mu.Lock()
	if v.stateLocked() == StateUninitialized {
		v.mu.Unlock()
		return ErrVaultUninitialized
	}

	// Check the provider is registered AND writable.
	if _, ok := v.reg.Writable(p); !ok {
		if _, exists := v.reg.Get(p); exists {
			v.mu.Unlock()
			return unavailable(p, ReasonDenied, errors.New("provider is not writable"))
		}
		v.mu.Unlock()
		return unavailable(p, ReasonUnknownProvider, fmt.Errorf("provider %q is not registered", p))
	}

	oldDefault := v.doc.DefaultProvider
	v.doc.DefaultProvider = p
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.doc.DefaultProvider = oldDefault // restore
		v.mu.Unlock()
		return fmt.Errorf("save document: %w", saveErr)
	}
	v.mu.Unlock()
	return nil
}

// --- credential.SecretStore ---

// Create implements credential.SecretStore: mints a fresh reference, journals
// PhasePrepared, delegates to the default writable provider, then journals
// PhaseSecretWritten together with the catalogue record (ADR-0016). Callers
// that know the secret's name and kind — connection saves, the Secrets page —
// use CreateNamed; this form records a nameless password-kind secret, which
// the surfaces render by fallback.
func (v *Vault) Create(ctx context.Context, value credential.Secret) (credential.SecretID, error) {
	id, _, err := v.createNamed(ctx, value, SecretMeta{Kind: KindPassword}, false)
	return id, err
}

// CreateNamed is Create with the secret's catalogue metadata: the display
// name (generated from host and user by connection saves, asked of the user
// on the Secrets page) and the kind. The name joins the journal at
// PhasePrepared and is persisted with the record at PhaseSecretWritten — it
// is never written by a second, independent path (ADR-0016).
func (v *Vault) CreateNamed(ctx context.Context, value credential.Secret, meta SecretMeta) (credential.SecretID, error) {
	id, _, err := v.createNamedResolved(ctx, value, meta, false)
	return id, err
}

// CreateNamedResolved is CreateNamed with atomic name-collision resolution:
// when the requested name is already taken by a catalogue record, the next
// free suffixed name (openrouter.ai-2, openrouter.ai-3, …) is chosen under
// the vault lock, in the same sequence as the journal and the record, and
// the name ACTUALLY used comes back. Two tabs saving at once can therefore
// never both claim a name the renderer predicted — the renderer must never
// predict that openrouter.ai-2 is free; the vault is where the real name is
// decided. The idempotency that keeps a lost response from minting a second
// suffixed secret lives at the caller: the save path holds the capture and
// never re-runs the vault for a settled outcome.
func (v *Vault) CreateNamedResolved(ctx context.Context, value credential.Secret, meta SecretMeta) (credential.SecretID, string, error) {
	return v.createNamedResolved(ctx, value, meta, true)
}

func (v *Vault) createNamedResolved(ctx context.Context, value credential.Secret, meta SecretMeta, resolveCollisions bool) (credential.SecretID, string, error) {
	if err := validateKind(meta.Kind); err != nil {
		return "", "", err
	}
	switch {
	case meta.Kind == KindSudoPassword && meta.SudoBinding != nil:
		binding, ok := meta.SudoBinding.normalized()
		if !ok {
			return "", "", ErrInvalidSudoBinding
		}
		if err := value.Use(sudoask.ValidateSecret); err != nil {
			return "", "", err
		}
		meta.SudoBinding = &binding
	case meta.Kind == KindSudoPassword || meta.SudoBinding != nil:
		return "", "", ErrInvalidSudoBinding
	}
	meta.Name = strings.TrimSpace(meta.Name)
	if err := validateSecretName(meta.Name); err != nil {
		return "", "", err
	}
	return v.createNamed(ctx, value, meta, resolveCollisions)
}

func (v *Vault) createNamed(ctx context.Context, value credential.Secret, meta SecretMeta, resolveCollisions bool) (credential.SecretID, string, error) {
	t0 := time.Now()

	v.mu.Lock()
	st := v.stateLocked()
	switch st {
	case StateUninitialized:
		v.mu.Unlock()
		v.logger.Info("vault: refusing Create, not initialized")
		return "", "", ErrVaultUninitialized
	case StateSealed:
		hasInstance := v.doc.Instance != ""
		v.mu.Unlock()
		// Logged because "the page says unlocked and the write says sealed" is
		// otherwise indistinguishable from a genuine contradiction: nothing on
		// this path said anything at INFO, so a whole diagnosis had to proceed
		// by elimination.
		v.logger.Info("vault: refusing Create, sealed", "hasInstance", hasInstance)
		return "", "", ErrVaultSealed
	}
	gen := v.gen
	if meta.SudoBinding != nil && v.sudoBindingTakenLocked(*meta.SudoBinding) {
		v.mu.Unlock()
		return "", "", ErrSudoBindingConflict
	}

	// Collision resolution happens HERE, under the lock, before the journal
	// is written: the resolved name rides the same sequence as the record
	// (ADR-0016), and two concurrent creates cannot both pick the same
	// suffix.
	name := meta.Name
	if resolveCollisions && name != "" {
		name = nextAvailableNameLocked(v.doc.Secrets, name)
	}

	prov, err := v.defaultWritableLocked()
	if err != nil {
		v.mu.Unlock()
		return "", "", err
	}
	provID := prov.ID()

	id, mintErr := mintID(provID)
	if mintErr != nil {
		v.mu.Unlock()
		return "", "", mintErr
	}
	// Journal PhasePrepared before delegating. The entry carries the
	// catalogue metadata (ADR-0016): the name rides the sequence from here.
	v.doc.Journal = append(v.doc.Journal, JournalEntry{
		Op:          "create",
		NewID:       id,
		Phase:       PhasePrepared,
		Name:        name,
		Kind:        meta.Kind,
		SudoBinding: meta.SudoBinding,
	})
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.mu.Unlock()
		return "", "", fmt.Errorf("journal save: %w", saveErr)
	}
	v.mu.Unlock() // release before provider call

	// Delegation — provider call outside lock.
	putErr := prov.Put(ctx, id, value)

	v.mu.Lock()
	defer v.mu.Unlock()

	// Reject the result if the vault moved under the write. Two DIFFERENT
	// things can have happened and they used to share one error, which made
	// them indistinguishable from outside: the vault was sealed (rootKey
	// cleared), or the generation advanced while the provider call was in
	// flight. Reporting the second as ErrVaultSealed tells the UI to raise
	// Unlock — and unlocking does not fix a generation change, so the user
	// unlocks, retries, and is asked to unlock again, forever. That loop is
	// what nocx-25k9.20 records.
	if v.rootKey == nil {
		// Journal entry survives for reconciliation — do not clear it.
		v.logger.Warn("create rejected: vault sealed during the provider call",
			"secretID", id, "provider", provID, "duration", time.Since(t0))
		return "", "", ErrVaultSealed
	}
	if v.gen != gen {
		// Journal entry survives for reconciliation — do not clear it.
		v.logger.Warn("create rejected: vault generation advanced during the provider call",
			"secretID", id, "provider", provID,
			"genAtStart", gen, "genNow", v.gen, "duration", time.Since(t0))
		return "", "", ErrVaultGenerationChanged
	}

	// The put failed — the journal entry survives for reconciliation.
	if putErr != nil {
		v.logger.Warn("provider put failed",
			"secretID", id, "provider", provID,
			"error", putErr, "duration", time.Since(t0))
		return "", "", putErr
	}

	// Advance to PhaseSecretWritten and land the catalogue record in the
	// SAME save (ADR-0016): the value and the name are two writes in one
	// sequence, never two paths. A crash before this save leaves the entry
	// at PhasePrepared with no record — Reconcile deletes the orphan; a
	// crash after leaves the record proving the secret exists. The entry
	// itself stays until the caller attaches a metadata target and commits
	// (ADR-0011 §4).
	for i := range v.doc.Journal {
		if v.doc.Journal[i].NewID == id {
			if meta.SudoBinding == nil {
				v.doc.Journal[i].Phase = PhaseSecretWritten
			} else {
				// The bound catalogue row is the only metadata owner.
				v.doc.Journal[i] = JournalEntry{}
			}
			break
		}
	}
	v.setRecordLocked(SecretRecord{ID: id, Name: name, Kind: meta.Kind, SudoBinding: meta.SudoBinding})
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		return "", "", fmt.Errorf("save after create: %w", saveErr)
	}

	v.logger.Info("secret created",
		"secretID", id, "provider", provID, "duration", time.Since(t0))
	return id, name, nil
}

// nextAvailableNameLocked returns the requested name when no catalogue
// record uses it, else name-2, name-3, … — the first free suffix. Must hold
// v.mu: the check and the journal write must be one critical section, or
// two concurrent creates would both pick the same suffix.
func nextAvailableNameLocked(records []SecretRecord, name string) string {
	if !nameTaken(records, name) {
		return name
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", name, i)
		if !nameTaken(records, candidate) {
			return candidate
		}
	}
}

func nameTaken(records []SecretRecord, name string) bool {
	for _, r := range records {
		if r.Name == name {
			return true
		}
	}
	return false
}

// ReasonUnknownProvider is returned when a provider ID does not match any
// registered provider. It is a routing/configuration error, not a provider
// health status — no Provider.Status() implementation returns it.
const ReasonUnknownProvider = "unknown-provider"

// Get resolves id to a provider and reads the secret. It never falls back to
// the default provider — an unregistered tag returns ErrProviderUnavailable
// with ReasonUnknownProvider (spec §6 invariant 5).
//
// A secret obtained before a seal remains readable afterwards (spec §4.5):
// once bytes are out, the Vault does not own their lifetime.
func (v *Vault) Get(ctx context.Context, id credential.SecretID) (credential.Secret, error) {
	return v.readSecret(ctx, id, func(record SecretRecord) bool {
		if record.Kind == KindSudoPassword || record.SudoBinding != nil {
			return false
		}
		for _, entry := range v.doc.Journal {
			if entry.NewID == id && entry.Kind == KindSudoPassword {
				return false
			}
		}
		return true
	})
}

// authorize runs with the catalogue locked on both sides of provider access.
func (v *Vault) readSecret(ctx context.Context, id credential.SecretID, authorize func(SecretRecord) bool) (credential.Secret, error) {
	t0 := time.Now()

	// Parse first (behaviour 9): a malformed reference fails without touching
	// any provider or checking state.
	pID, err := parseID(id)
	if err != nil {
		return credential.Secret{}, err
	}

	v.mu.Lock()
	record, _ := recordFor(v.doc.Secrets, id)
	if !authorize(record) || v.importPendingLocked(id) {
		v.mu.Unlock()
		return credential.Secret{}, ErrSecretNotFound
	}
	st := v.stateLocked()
	if st == StateUninitialized {
		v.mu.Unlock()
		return credential.Secret{}, ErrVaultUninitialized
	}
	if st == StateSealed {
		v.mu.Unlock()
		return credential.Secret{}, ErrVaultSealed
	}
	gen := v.gen
	v.mu.Unlock()

	// Route to the named provider — never the default.
	p, ok := v.reg.Get(pID)
	if !ok {
		return credential.Secret{}, unavailable(pID, ReasonUnknownProvider,
			fmt.Errorf("provider %q is not registered", pID))
	}

	sec, err := p.Get(ctx, id)
	if err != nil {
		v.logger.Warn("provider get failed",
			"secretID", id, "provider", pID, "error", err, "duration", time.Since(t0))
		return credential.Secret{}, err
	}

	// Re-check generation: reject result if Seal happened during the call
	// (defect 4). A Secret already returned to the caller before the re-check
	// stays readable (spec §4.5 honest limit).
	v.mu.Lock()
	if v.gen != gen || v.rootKey == nil {
		v.mu.Unlock()
		v.logger.Warn("get result rejected by generation change",
			"secretID", id, "provider", pID, "duration", time.Since(t0))
		return credential.Secret{}, ErrVaultSealed
	}
	record, _ = recordFor(v.doc.Secrets, id)
	if !authorize(record) || v.importPendingLocked(id) {
		v.mu.Unlock()
		return credential.Secret{}, ErrSecretNotFound
	}
	v.mu.Unlock()

	v.logger.Info("secret retrieved",
		"secretID", id, "provider", pID, "duration", time.Since(t0))
	return sec, nil
}

// Delete removes the secret from its provider. Following ADR-0011 §4, the
// reference is removed first (journal cleared), then the provider delete is
// retriable (the entry survives if the provider call fails).
//
// A provider that answers "excluded" is the exception to that retry rule: a
// reference into a store this build never reaches cannot be read by any build
// with this stance, so forgetting it is the whole of the deletion and the
// journal is cleared as on success (ALX-3350).
func (v *Vault) Delete(ctx context.Context, id credential.SecretID) error {
	t0 := time.Now()

	pID, err := parseID(id)
	if err != nil {
		return err
	}

	v.mu.Lock()
	st := v.stateLocked()
	switch st {
	case StateUninitialized:
		v.mu.Unlock()
		return ErrVaultUninitialized
	case StateSealed:
		v.mu.Unlock()
		return ErrVaultSealed
	}
	if v.importPendingLocked(id) {
		v.mu.Unlock()
		return ErrSecretNotFound
	}
	gen := v.gen

	prov, ok := v.reg.Writable(pID)
	v.mu.Unlock()

	if !ok {
		return unavailable(pID, ReasonUnknownProvider,
			fmt.Errorf("provider %q is not writable", pID))
	}

	// Journal the deletion before the provider call.
	v.mu.Lock()
	// Re-check state and gen before journaling and delegating (defect 8).
	if v.rootKey == nil || v.gen != gen {
		v.mu.Unlock()
		return ErrVaultSealed
	}
	record, _ := recordFor(v.doc.Secrets, id)
	if record.Kind == KindSudoPassword && v.sudoMutationPendingLocked(id) {
		v.mu.Unlock()
		return ErrVaultGenerationChanged
	}
	v.doc.Journal = append(v.doc.Journal, JournalEntry{
		Op:    "delete",
		NewID: id,
		Phase: PhasePrepared,
		Kind:  record.Kind,
	})
	// The catalogue record goes with the journal write, not after the
	// provider delete: deletion is metadata-first (ADR-0011 §4), and the
	// record is metadata. A failed provider delete leaves an invisible
	// orphan, never a dangling row.
	dropRecord(&v.doc, id)
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.mu.Unlock()
		return fmt.Errorf("journal save: %w", saveErr)
	}
	v.mu.Unlock()

	// Provider call outside lock.
	delErr := prov.Delete(ctx, id)

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.gen != gen || v.rootKey == nil {
		v.logger.Warn("delete result rejected by generation change",
			"secretID", id, "provider", pID, "duration", time.Since(t0))
		return ErrVaultSealed
	}

	// A reference into a store this build never reaches is already unreachable:
	// no build with this stance can ever read it, so removing it IS complete.
	// Failing here left the journal entry retrying forever and turned the row
	// into one Settings → Secrets could never delete (ALX-3350).
	if delErr != nil && outOfPlay(delErr, pID) {
		v.clearJournalEntryLocked(id)
		if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
			return fmt.Errorf("save after delete: %w", saveErr)
		}
		v.logger.Info("secret forgotten: its store is out of play in this build",
			"secretID", id, "provider", pID, "duration", time.Since(t0))
		return nil
	}

	// Clear journal on success; retain on failure so reconciliation retries.
	if delErr != nil {
		v.logger.Warn("provider delete failed",
			"secretID", id, "provider", pID,
			"error", delErr, "duration", time.Since(t0))
		return delErr
	}

	v.clearJournalEntryLocked(id)
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		return fmt.Errorf("save after delete: %w", saveErr)
	}

	v.logger.Info("secret deleted",
		"secretID", id, "provider", pID, "duration", time.Since(t0))
	return nil
}

// Exists reports whether a secret exists in its named provider.
func (v *Vault) Exists(ctx context.Context, id credential.SecretID) (bool, error) {
	pID, err := parseID(id)
	if err != nil {
		return false, err
	}

	v.mu.Lock()
	st := v.stateLocked()
	switch st {
	case StateUninitialized:
		v.mu.Unlock()
		return false, ErrVaultUninitialized
	case StateSealed:
		v.mu.Unlock()
		return false, ErrVaultSealed
	}
	if v.importPendingLocked(id) {
		v.mu.Unlock()
		return false, nil
	}
	gen := v.gen
	v.mu.Unlock()

	p, ok := v.reg.Get(pID)
	if !ok {
		return false, unavailable(pID, ReasonUnknownProvider,
			fmt.Errorf("provider %q is not registered", pID))
	}

	_, err = p.Get(ctx, id)

	// Re-check generation before error mapping (defect 4): an in-flight
	// operation must not deliver a result if Seal happened during the call.
	v.mu.Lock()
	if v.gen != gen || v.rootKey == nil {
		v.mu.Unlock()
		return false, ErrVaultSealed
	}
	v.mu.Unlock()

	if err != nil {
		// Only ErrSecretNotFound maps to absence (defect 9).
		// Denied, timeout, locked, and corrupt all propagate.
		if errors.Is(err, ErrSecretNotFound) {
			return false, nil
		}
		return false, err
	}

	return true, nil
}

// --- helpers ---

// defaultWritableLocked returns the default writable provider. Must hold v.mu.
func (v *Vault) defaultWritableLocked() (WritableProvider, error) {
	p, ok := v.reg.Writable(v.doc.DefaultProvider)
	if !ok {
		return nil, unavailable(v.doc.DefaultProvider, ReasonUnknownProvider,
			fmt.Errorf("default provider %q is not writable", v.doc.DefaultProvider))
	}
	return p, nil
}

// unlocker is satisfied by providers that need a root key to operate (e.g.
// the file provider). The vault discovers them by type assertion.
type unlocker interface {
	Unlock(rootKey []byte) error
}

// locker is satisfied by providers whose secrets must be wiped on seal.
type locker interface {
	Lock()
}

// dataKeyCreator is satisfied by providers that need a data key during setup.
type dataKeyCreator interface {
	NewDataKey() ([]byte, error)
	SetInstanceID(id string)
}

// clearJournalEntryLocked removes the journal entry for id, if any.
func (v *Vault) clearJournalEntryLocked(id credential.SecretID) {
	for i := range v.doc.Journal {
		if v.doc.Journal[i].NewID == id {
			v.doc.Journal[i] = JournalEntry{} // zero value = cleared
			return
		}
	}
}

// AttachTarget records who will reference the secret in metadata. This is
// step 1 of the two-phase commit that clears the journal entry left by Create.
func (v *Vault) AttachTarget(ctx context.Context, id credential.SecretID, target string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.doc.Journal {
		if v.doc.Journal[i].NewID == id && v.doc.Journal[i].Phase == PhaseSecretWritten {
			v.doc.Journal[i].Target = target
			return saveDocument(v.store, v.doc)
		}
	}
	return fmt.Errorf("no PhaseSecretWritten entry for %q", id)
}

// CommitMetadata advances the journal entry to PhaseMetadataRepointed,
// best-effort deletes the old secret if one is named, then clears the entry.
func (v *Vault) CommitMetadata(ctx context.Context, id credential.SecretID) error {
	v.mu.Lock()

	// Find the entry and save the old ID before clearing.
	var oldID credential.SecretID
	var found bool
	for i := range v.doc.Journal {
		if v.doc.Journal[i].NewID == id && v.doc.Journal[i].Phase == PhaseSecretWritten {
			oldID = v.doc.Journal[i].OldID
			v.doc.Journal[i].Phase = PhaseMetadataRepointed
			found = true
			break
		}
	}
	if !found {
		v.mu.Unlock()
		return fmt.Errorf("no PhaseSecretWritten entry for %q", id)
	}

	// The old secret's record dies with the old secret: a record naming a
	// value that is about to be deleted is a dangling row (ADR-0016). It is
	// dropped in the same write as the phase advance, like Delete drops it
	// with the journal — metadata first.
	if oldID != "" {
		dropRecord(&v.doc, oldID)
	}
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.mu.Unlock()
		return fmt.Errorf("save before finalize: %w", saveErr)
	}
	v.mu.Unlock()

	// Best-effort delete the old secret outside lock.
	if oldID != "" {
		pID, pErr := parseID(oldID)
		if pErr == nil {
			if wp, ok := v.reg.Writable(pID); ok {
				_ = wp.Delete(ctx, oldID)
			}
		}
	}

	// Clear the journal entry.
	v.mu.Lock()
	v.clearJournalEntryLocked(id)
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.mu.Unlock()
		return fmt.Errorf("save after finalize: %w", saveErr)
	}
	v.mu.Unlock()

	return nil
}

// setRecordLocked upserts a catalogue record by SecretID. Must hold v.mu.
func (v *Vault) setRecordLocked(rec SecretRecord) {
	for i := range v.doc.Secrets {
		if v.doc.Secrets[i].ID == rec.ID {
			v.doc.Secrets[i] = rec
			return
		}
	}
	v.doc.Secrets = append(v.doc.Secrets, rec)
}

// RenameSecret sets the display name of a secret, addressing it by the
// renderer-addressable row handle rather than by a SecretID (nocx-jb20.1:
// the reference is never accepted from the renderer as an identifier).
// inputs are the same credential metadata BuildInventory takes, so a secret
// referenced by metadata but never recorded (pre-ADR-0016) can be resolved
// and gains its record here.
//
// Refuses an empty name — a renamed secret is never left nameless — and
// refuses sealed/uninitialized vaults like every other mutation.
func (v *Vault) RenameSecret(ctx context.Context, row string, name string, inputs []CredentialInventory) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	st := v.stateLocked()
	switch st {
	case StateUninitialized:
		return ErrVaultUninitialized
	case StateSealed:
		return ErrVaultSealed
	}

	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("secret name is required")
	}
	if err := validateSecretName(name); err != nil {
		return err
	}

	id, kind, ok := v.resolveRowLocked(row, inputs)
	if !ok {
		return fmt.Errorf("unknown secret row %q", row)
	}
	if err := validateKind(kind); err != nil {
		return err
	}

	// A recorded secret keeps its recorded kind — the vault is the kind's
	// owner once it has been recorded. An unrecorded reference takes the kind
	// its metadata implies.
	for i := range v.doc.Secrets {
		if v.doc.Secrets[i].ID == id {
			v.doc.Secrets[i].Name = name
			return saveDocument(v.store, v.doc)
		}
	}
	v.doc.Secrets = append(v.doc.Secrets, SecretRecord{ID: id, Name: name, Kind: kind})
	return saveDocument(v.store, v.doc)
}

// ReplaceSecret overwrites the material behind an existing secret, addressed
// by the renderer-addressable row handle rather than by a SecretID
// (nocx-jb20.1: the reference is never accepted from the renderer as an
// identifier). The reference does NOT change: the new value is written to the
// SAME SecretID through the owning provider, so every connection referencing
// the secret keeps working and the catalogue record (name, kind) is untouched.
// inputs are the same credential metadata BuildInventory takes, so a secret
// referenced by metadata but never recorded (pre-ADR-0016) can be resolved
// the way RenameSecret resolves it.
//
// The write is journaled before the provider call, like every other provider
// write (spec §4.2) — a replace that times out may still land, and the entry
// is what makes that reconcilable. A replace is single-store (value only; the
// record is untouched), so reconciliation has nothing to repair: whichever
// half of the write landed, the id still names a valid secret.
func (v *Vault) ReplaceSecret(ctx context.Context, row string, value credential.Secret, inputs []CredentialInventory) error {
	t0 := time.Now()

	v.mu.Lock()
	st := v.stateLocked()
	switch st {
	case StateUninitialized:
		v.mu.Unlock()
		v.logger.Info("vault: refusing ReplaceSecret, not initialized")
		return ErrVaultUninitialized
	case StateSealed:
		v.mu.Unlock()
		v.logger.Info("vault: refusing ReplaceSecret, sealed")
		return ErrVaultSealed
	}
	gen := v.gen

	id, _, ok := v.resolveRowLocked(row, inputs)
	if !ok {
		v.mu.Unlock()
		return fmt.Errorf("unknown secret row %q", row)
	}

	provID, err := parseID(id)
	if err != nil {
		v.mu.Unlock()
		return err
	}
	prov, ok := v.reg.Writable(provID)
	if !ok {
		v.mu.Unlock()
		return unavailable(provID, ReasonUnknownProvider,
			fmt.Errorf("provider %q is not writable", provID))
	}

	for i := range v.doc.Secrets {
		if v.doc.Secrets[i].ID == id && v.doc.Secrets[i].Kind == KindSudoPassword {
			if err := value.Use(sudoask.ValidateSecret); err != nil {
				v.mu.Unlock()
				return err
			}
			if v.sudoMutationPendingLocked(id) {
				v.mu.Unlock()
				return ErrVaultGenerationChanged
			}
			// Invalidate outstanding confirmations before the provider can
			// write a replacement. Persist the revision with the journal.
			v.doc.Secrets[i].SudoRevision++
			break
		}
	}

	// Journal PhasePrepared before delegating — the same discipline as every
	// other provider write (spec §4.2).
	v.doc.Journal = append(v.doc.Journal, JournalEntry{
		Op:    "replace",
		NewID: id,
		Phase: PhasePrepared,
	})
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		v.mu.Unlock()
		return fmt.Errorf("journal save: %w", saveErr)
	}
	v.mu.Unlock() // release before provider call

	// Delegation — provider call outside lock.
	putErr := prov.Put(ctx, id, value)

	v.mu.Lock()
	defer v.mu.Unlock()

	// Reject the result if the vault moved under the write (nocx-25k9.20):
	// sealed, or the generation advanced while the provider call was in
	// flight. Either way the journal entry survives for reconciliation.
	if v.rootKey == nil {
		v.logger.Warn("replace rejected: vault sealed during the provider call",
			"secretID", id, "provider", provID, "duration", time.Since(t0))
		return ErrVaultSealed
	}
	if v.gen != gen {
		v.logger.Warn("replace rejected: vault generation advanced during the provider call",
			"secretID", id, "provider", provID,
			"genAtStart", gen, "genNow", v.gen, "duration", time.Since(t0))
		return ErrVaultGenerationChanged
	}
	if putErr != nil {
		v.logger.Warn("provider put failed",
			"secretID", id, "provider", provID,
			"error", putErr, "duration", time.Since(t0))
		return putErr
	}

	// The write landed. Clear the journal entry: nothing downstream commits a
	// replace — the vault owns the whole sequence — so the vault clears it.
	for i := range v.doc.Journal {
		if v.doc.Journal[i].Op == "replace" && v.doc.Journal[i].NewID == id {
			v.doc.Journal[i] = JournalEntry{}
			break
		}
	}
	if saveErr := saveDocument(v.store, v.doc); saveErr != nil {
		return fmt.Errorf("save after replace: %w", saveErr)
	}

	v.logger.Info("secret replaced",
		"secretID", id, "provider", provID, "duration", time.Since(t0))
	return nil
}

// ResolveRow maps a renderer-addressable row handle to the SecretID behind
// it — the inverse half of the inventory's row minting. Backend-only: the
// renderer is never handed a SecretID, and the row handle is the only
// identifier it is allowed to hold (nocx-jb20.1). The row set is the same one
// BuildInventory shows: vault records first, then references in the
// credential metadata (so a pre-ADR-0016 secret can be resolved too).
//
// The transport uses this to clear credential references (metadata first,
// ADR-0011 §4) before the stored secret is deleted.
func (v *Vault) ResolveRow(row string, inputs []CredentialInventory) (credential.SecretID, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	id, _, ok := v.resolveRowLocked(row, inputs)
	return id, ok
}

// ResolveCredentialRow resolves a row for SSH profile and default bindings.
func (v *Vault) ResolveCredentialRow(row string, inputs []CredentialInventory) (credential.SecretID, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	id, kind, ok := v.resolveRowLocked(row, inputs)
	if kind == KindSudoPassword {
		return "", false
	}
	return id, ok
}

// resolveRowLocked maps a row handle to its (SecretID, kind). Records are the
// primary source; unrecorded references come from the credential metadata.
// Must hold v.mu.
func (v *Vault) resolveRowLocked(row string, inputs []CredentialInventory) (credential.SecretID, string, bool) {
	for _, rec := range v.doc.Secrets {
		if rowID(rec.ID) == row {
			if v.importPendingLocked(rec.ID) {
				return "", "", false
			}
			return rec.ID, rec.Kind, true
		}
	}
	for _, cred := range inputs {
		for _, sr := range collectRefs(cred) {
			if rowID(sr.ref) == row {
				if v.importPendingLocked(sr.ref) {
					return "", "", false
				}
				return sr.ref, sr.kind, true
			}
		}
	}
	return "", "", false
}

// ProviderSnapshot is a read-only projection of a provider for the vault.status
// RPC. It carries no entry names, no locators and nothing from which a storage
// location can be reconstructed.
type ProviderSnapshot struct {
	ID       ProviderID `json:"id"`
	Writable bool       `json:"writable"`
	Ready    bool       `json:"ready"`
	Reason   Reason     `json:"reason,omitempty"`
}

// Snapshot is a consistent view of the vault at one moment. It is the response
// shape for vault.status and the payload for vault.changed broadcasts.
type Snapshot struct {
	State State `json:"-"`

	// HasPassphrase is STATE: the vault document contains a passphrase
	// envelope. True of every initialized vault since ADR-0050 step 1 — the
	// mode that had none is gone — so what it now distinguishes is an
	// initialized vault from one that has never been set up.
	HasPassphrase bool `json:"hasPassphrase"`

	// AutoSealMinutes is the configured idle auto-seal timeout. 0 = off.
	// The Snapshot is the transport projection, so Live (mutable) values are
	// always read under the lock and are never stale for long — see the method
	// that constructs it for the exact locking window.
	AutoSealMinutes int `json:"autoSealMinutes"`

	// DefaultProvider is the store new secrets are written to. Empty on an
	// uninitialized vault, which has not chosen one yet.
	//
	// It is STATE and it is chosen exactly once, by Setup, from what was ready
	// at that moment — it never follows the machine afterwards. A keychain that
	// appears later does not silently take over the store of record, because
	// secrets already written to the file provider would stay there while new
	// ones went elsewhere, and nothing would have told the user their material
	// is now in two places. Moving is SetDefaultProvider, and that is a
	// decision the user makes.
	DefaultProvider ProviderID `json:"defaultProvider"`

	Providers []ProviderSnapshot `json:"providers"`
}

// Snapshot returns a read-only projection of the vault for the transport layer.
// It holds no lock across provider calls: state and registry contents are read
// under the mutex, then released before each provider is queried.
func (v *Vault) Snapshot(ctx context.Context) Snapshot {
	v.mu.Lock()
	state := v.stateLocked()
	hasPass := v.doc.Passphrase != nil
	autoSealMins := v.doc.AutoSealMinutes
	defaultProv := v.doc.DefaultProvider
	providers := v.reg.List()
	v.mu.Unlock()
	snap := Snapshot{
		State:           state,
		HasPassphrase:   hasPass,
		AutoSealMinutes: autoSealMins,
		DefaultProvider: defaultProv,
	}

	for _, p := range providers {
		status := p.Status(ctx)
		_, writable := p.(WritableProvider)
		ps := ProviderSnapshot{
			ID:       p.ID(),
			Writable: writable,
			Ready:    status.Ready,
			Reason:   status.Reason,
		}
		snap.Providers = append(snap.Providers, ps)
	}

	return snap
}

// MarshalJSON serialises Snapshot with a string state value.
func (s Snapshot) MarshalJSON() ([]byte, error) {
	type alias struct {
		State           string             `json:"state"`
		HasPassphrase   bool               `json:"hasPassphrase"`
		AutoSealMinutes int                `json:"autoSealMinutes"`
		Providers       []ProviderSnapshot `json:"providers"`
	}
	return json.Marshal(alias{
		State:           s.State.String(),
		HasPassphrase:   s.HasPassphrase,
		AutoSealMinutes: s.AutoSealMinutes,
		Providers:       s.Providers,
	})
}
