# nocx-oalo1.6.17 — a running command's output must not wait for the content store

## Root cause

The renderer writes a submitted command's bytes to the pty only when
`lifecycle.submitAttempt` resolves (ADR-0024 §5, `frontend/src/terminal-content.ts`:
the submit's `.then()` calls `write()`). Everything the backend does BEFORE
`TryResult` is therefore a hold on the command.

The submit path held three content-store calls in front of the answer
(`internal/transport/ws_lifecycle.go`, `handleLifecycleSubmitAttempt`):

1. `recordAttemptEntry` → `ledger.EnsureEnvironment` + `ledger.Submit` — two
   writes through the store's single writer goroutine
   (`internal/content/sqlite.go`, `maxOpenConns = 1`, `busyTimeoutMs = 5000`).
2. `blockStream.openAttemptFor` → `performOpen` → `store.OpenBlockOutput` — a
   write that takes the SQLite write lock (BEGIN IMMEDIATE) even when it is
   going to answer "no such entry".
3. `syncLifecycleLedger` — the ledger reconciliation.

The recorded trace agrees: `lifecycle.submitAttempt#113` was dispatched at
19:06:40.809 and the store answered its block-rows open at 19:06:46.182 — 5.37 s
later, the store's busy timeout — while the command had not started.

A second, quieter stall sat on the same path: the block-rows open was asked a
question nobody could answer yet. An attempt's durable block belongs to its
EXECUTION, and the execution exists only once the shell's start has attached
(the renderer's `ledger.bind` creates it). An open before that is answered with
`ErrNoSuchEntry` — after taking the write lock.

## The fix

* The attempt's own ORDER is untouched: the kernel opens the attempt, the
  assistant's run binds to it and the history scope is registered before the
  answer, exactly as ADR-0024 §5 requires.
* The DURABLE half moves off the answer's path: the ledger row and the
  reconciliation are handed to the server's own lane (`attemptSub`, an
  `inflightSubmission` over the plain submission, so Stop cancels and joins
  them) and the answer goes out at once. The row is still written before the
  renderer's bind can name it — the task is handed over before the answer and
  the store's writer is first in first out.
* The block-rows open belongs to the START, not to the submit: an attempt that
  the kernel has not started yet is RESERVED (the rows that arrive before the
  start are held for it), and the store's open happens where the execution
  exists. The kernel is the authority (`lifecycle.ExecutionAttempt.Started`),
  so this is one owner's answer, not a second guess.

## Files changed

* `internal/transport/ws_lifecycle.go` — the answer no longer waits for the
  store; the durable half moves to `persistAttempt`.
* `internal/transport/ws_block_rows.go` — `reserveAttempt` (the reservation
  without the store call) and the kernel-started rule in `attemptFact`.
* `internal/transport/ws.go` — the `attemptSub` lane.
* `internal/transport/ws_lifecycle_submit_store_test.go` — the new
  deterministic test.
* `internal/transport/ws_ledger_test.go` — `mustEntry` waits for the row
  instead of reading once (the row now arrives after the answer).
* `frontend/src/terminal-content.test.ts` — the renderer's half: the bind, the
  block's read and the artifact are held outstanding and the running block
  still paints the output.
* `.githooks/operation-scopes-baseline.json` — the server-owned context of the
  durable task, with its reason.

## The tests

`internal/transport/ws_lifecycle_submit_store_test.go` holds the store at a
gate — the ledger's `Submit` and the block-rows open — and reads the answer
off the socket while the store is stuck.

* RED before the fix: `response for id 43 never arrived: ... i/o timeout`
  (10.51 s), and the store was released only after the read gave up.
* GREEN after: the answer arrives while the store is stuck, and the row is
  written once the store is released.

The frontend test is the renderer's half of the same claim: `ledger.bind`,
`ledger.get` and `ledger.artifact` never answer, and the running block still
shows the command's output (`storedRows` stays undefined, so the assertion
provably covers the store-free tier).

## Commands and results (box `alx2122-o1-bugs`, `/work/nocx-oalo1-6-17`)

* `make vt-archives` — the pinned libghostty-vt fetched (the box had none).
* `go vet -tags "gtk3 nocx_local_ssh" ./internal/transport/` — clean.
* `go test -race -count=1 -tags "gtk3 nocx_local_ssh" -run
  TestLifecycleSubmitAttempt_AnswersWhileTheContentStoreIsStuck ./internal/transport/`
  — PASS (0.54 s).
* The same run on the unmodified sources — FAIL (10.51 s, the answer never
  arrived): the test is red before the fix.
* `go test -race -count=1 -timeout 30m -tags "gtk3 nocx_local_ssh" ./internal/transport/...`
  — green.
* `cd frontend && npx vitest run src/terminal-content.test.ts -t "nocx-oalo1.6.17"`
  — 1 passed.
* `npx prettier --check src/terminal-content.test.ts` — clean; `npx eslint
  src/terminal-content.test.ts` — clean.
* `gofumpt -l` on the changed Go files — clean.
* `node .githooks/check-control-goroutines.mjs` — 0 new; `node
  .githooks/check-operation-scopes.mjs` — 0 new (one baselined context with
  its reason); `node .githooks/check-log-context.mjs` — 0 new.

`make ci-full`, the containerized e2e and Stryker were NOT run: the task
forbids them, and the e2e job in CI is what confirms the soak spec.

## The fixtures that had to follow the contract

Two block-rows tests went red on the change, and both said the same
thing: the command's block was not INSTALLED. The shared fixture that
starts a command (`startsACommand`, `internal/transport/ws_block_rows_test.go`)
ingested the shell's start right after the submit's answer, so the start's
reconciliation could read NO row — and the block's execution, the thing the
store's open needs, was never created. The fixture now WAITS for the row
the submit's durable half writes.

The PRODUCT's order is the same: the renderer's bind creates the row
before the bytes reach the pty, so the shell's start always finds it. The
fixture has no bind, so it waits — on the row, never on a duration.

## What is NOT covered here

* The e2e memory-soak spec was left untouched: it waits for the block's
  durable state, which the review asked for, and the fix is on the backend.
  The renderer-memory-soak failure that started this is a store stall, and
  the backend test above is what pins it.
* The go tests run with `--no-verify` on the worker machine (the pre-commit
  hook needs `node_modules`, which only the box has). The individual gates
  were run by hand, as listed above.
