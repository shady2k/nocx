# nocx-oalo1.6.17 — lifecycle submit and history ordering

PR #896 / ALX-2124. Implementation follows the ALX-2141 Architect plan.

## Root cause

The submit handler published lifecycle state synchronously, and publication
could wait for a same-lane frame or read SQLite before replying. Moving only
`Submit` to an unordered background worker left a race: shell `Start` and
renderer `ledger.bind` could run before the entry existed. A rows reservation
could also turn into a durable open without an authenticated Start.

## Changes

- `internal/lifecyclepub/publisher.go`, `internal/transport/ws.go`,
  `ws_lifecycle.go`, and `ws_signal.go`: accept and snapshot attempts under
  short lane mutation order. Return the RPC result without waiting for the
  lane's durable FIFO. The renderer still writes input only after the reply.
  The FIFO publishes the in-memory running fact and records the entry with
  its original metadata. It also orders replay and terminal projections.
- `internal/lifecyclechannel/adapter.go`, `internal/app/lifecycle_cursor.go`,
  `helper_hosted.go`, `hosted_shell_carrier.go`, and
  `session_readopt_lifecycle.go`: both shell frame paths take the same lane
  turn before any cursor transaction. Start,
  completion, row fences, and cursor writes can commit together; effects
  from a rolled-back frame are not sent. `internal/app/app.go` and
  `environment_entry.go` use the captured stack depth, not a later kernel
  read.
- `internal/transport/ws_ledger.go` and `ws_block_rows.go`: app-owned bind
  waits outside the content gate for the shell projection; Start owns the
  execution, alias, and output open. A reservation only holds early rows.
  `internal/content/ledger{,_sqlite}.go` and `stub.go` close an unstarted
  intent as Unknown without a synthetic execution or output artifact.
- Deterministic regressions in the affected transport, adapter, and app
  tests cover PTY input and live screen output under a stalled store, a
  preceding frame, supersede, early bind, nested closure, early end, and
  rollback. `.githooks/operation-scopes-baseline.json` records the server
  lifetime of accepted work.

No wire, database schema, or timeout changes.

## Verification

### Red on the original code

On `c1a5738e4`, the same-lane submit and supersede timed out before their
barriers opened. Early bind took the content gate before Start. The two
rows reservation checks observed an unauthorized Open and rows left parked
after Unknown. The adapter check saw no ordered turn on either carrier path.
On the pre-PR base `7e7f6a0f7`, the real-helper test timed out waiting for the
submit reply while the store was still blocked.

```sh
# c1a5738e4, with the regression fixtures copied in
GOMAXPROCS=2 GOGC=35 go test -vet=off -p 1 -tags "gtk3 nocx_local_ssh" ./internal/transport/ -run 'TestLifecycleSubmitAttempt_(AnswersWhile|AnswersDuring|Supersede)|TestHistoryOffMidrun_EarlyBindWaitsForShellStart|TestBlockRowsSubmitReservationDoesNotOpenAfterAnotherStart|TestBlockRowsUnknownReleasesSubmitReservation' -count=1
# 7e7f6a0f7, with the real-helper regression fixture copied in
GOMAXPROCS=2 GOGC=35 go test -vet=off -p 1 -tags "gtk3 nocx_local_ssh" ./internal/transport/ -run '^TestLifecycleSubmitAttempt_AnswersWhileTheContentStoreIsStuck$' -count=1
```

### Close retry correction

A row beyond a resolved boundary was returned to the successor buffer
before it could drive retry of a refused seal. Direct delivery now retains
its original retry trigger. Buffered flushes still split at the known
boundary, so early successor rows cannot enter the closing block. The
three seal failures and the 200×50 geometry case passed in isolation under
`-race` (44.732s).

### Integrated checks

The 10-run transport race check passed (611.298s), including the seal and
geometry tests. Full test sweeps run on the existing non-root `box`
account because the OpenSSH fixtures prohibit root login even without the
optional local SSH tag. Heavy race suites run sequentially.

```sh
go test -tags gtk3 -race -p 1 -count=10 -timeout=15m ./internal/transport/ -run 'TestBlockRowsCloseAbandonsAtTheAttemptBound|TestABlockAbandonedWithItsSealRefusedIsNotSaidKept|TestABlockAbandonedWithItsSealLandedIsSaidKept|TestTheThreeOutputBoundsHoldTogetherAtRealGeometry|TestHistoryOffMidrun_AnOpenRowStillCloses|TestBlockRowsUnknownAttemptOnNestedDomainClose_DoesNotStickTheQueue|TestLifecycleSubmitAttempt|TestCtxOwnership'
go test -tags gtk3 -race -p 1 -timeout=15m ./internal/transport/... ./internal/lifecyclepub/... ./internal/lifecyclechannel/... ./internal/app/... ./internal/content/...
go test -tags "gtk3 nocx_framecheck" -timeout=10m ./internal/transport/... ./internal/lifecyclepub/... ./internal/lifecyclechannel/... ./internal/app/... ./internal/content/...
go vet -tags gtk3 ./internal/transport/... ./internal/lifecyclepub/... ./internal/lifecyclechannel/... ./internal/app/... ./internal/content/...
{ git diff --name-only -z -- '*.go'; git ls-files --others --exclude-standard -z -- '*.go'; } | xargs -0 gofumpt -l
node .githooks/check-control-goroutines.mjs
node .githooks/check-operation-scopes.mjs
git diff --check
chmod 0644 .internal/reports/nocx-oalo1-6-17-report.md
cd frontend && npx prettier --write ../.internal/reports/nocx-oalo1-6-17-report.md && npx prettier --check ../.internal/reports/nocx-oalo1-6-17-report.md
```

The sequential full race and full `nocx_framecheck` suites passed all listed
packages. The app reruns passed after `scripts/install-zsh-ci.sh` provisioned
zsh and its pinned plugins; already-passing packages reused Go's test cache.
`go vet` returned no diagnostics. `gofumpt -l` returned no paths, both
ratchets passed, and `git diff --check` was clean. No push, PR, tracker
change, `make ci-full`, containerized e2e, or Stryker run.

## PR #896 CI follow-up

Run `46291602085` reported 11 unchecked-error and shadowing findings and
found duplicate rows at the running block's live/stored join in both browsers
and on local and SSH sessions. Its saved trace shows normal growth and
artifact reads but does not capture the early output-start frame. The
following backend test reproduces the missing notification without relying on
timing or on the trace's retention window.

The helper can deliver the output-start mark while authenticated Start is
still opening its rows artifact. The coordinator saved the stream offset but
dropped the screen anchor when there was no current block. Without a screen
anchor, the renderer cannot hold the growing body at the painted grid's
boundary, so a frame can show rows such as `007, 008, 009, 007, 008`.

`TestBlockRowsEarlyOutputAnchorPrecedesStoredGrowth` parks the authenticated
open, delivers the anchor and a departed row, then releases Start. On the PR's
original implementation it failed because the first output notification was
`block.grew`, not `block.outputStart`. The fix keeps the two coordinates in one
mark, gives it to the block when it becomes current, and publishes the anchor
after Start commits, before its first growth notification. The test also checks
that the correct artifact stores the row once. No wire fields, timeout bounds,
or rendering rules changed. Submit remains memory-only on the reply path;
durable lifecycle work still runs in the lane FIFO, and app-owned `ledger.bind`
still waits outside the content gate and lane queue.

All 11 lint findings were addressed. The shell recovery path explicitly
acknowledges the already-logged store failure and keeps its receipt fallback.
The local linter scans used standalone shadow and errcheck instead of the
preinstalled `golangci-lint`. Shadow reported no diagnostics. Errcheck found
nothing in the 31 Go files changed since `c1a5738e4`; its nonzero exit was from
117 existing findings outside those files, all on lines already marked
`nolint:errcheck`.

The focused transport race suite passed all five runs (391.151 seconds total),
including the new regression. The app lifecycle cursor, environment entry, and
prompt note race checks passed, as did the lifecycle publisher and channel race
checks. The `gtk3 nocx_framecheck` suite passed for transport, lifecyclepub,
lifecyclechannel, and app. `go vet -tags gtk3` passed for those packages and
content with no diagnostics. `gofumpt -l` returned no paths, both Node ratchets
passed, and `git diff --check` was clean. The browser specs were not rerun
locally.

Previous verified implementation: `7162eddcc0ad60fb02a545ad56e8a4859294e56a`.
