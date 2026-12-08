# ADR-x3ky9s8b — One transport for every module, and a panel bridge that speaks v3

- **Status:** accepted (2026-12-08)
- **Date:** 2026-12-08
- **Taken from** `ALX-3249` — the Architect's design of the seam, after the owner's decision of
  2026-12-08 that the private `svc.Runner` seam would not go upstream. Supersedes
  **ADR-5pfm5ste decision item 3** (the bridge's closed `v2` vocabulary of four frames) and the
  bridge half of its _Consequences_; the rest of ADR-5pfm5ste — the document belongs to davish,
  the launcher, the session binding, the reasons — stands unchanged. Extends ADR-727g63tr.

## Context

The milestone said the panel shows **davish's** applets and that "we do not rewrite davish's
applets". The first attempt at an extension point was narrow: one owner for one-shot command
execution (`internal/runner`), a `svc.Runner` interface, and a `panel` launch mode that could
draw exactly one module. It was measured working (`ALX-3120`: 148 service names matched against
`systemctl`) and it was the wrong seam — measured, not guessed:

- `internal/conn/manager.go` hands out `*ssh.Client` and `*sftp.Client`, and `internal/audit/runner.go`
  opens its own SSH session. Replacing only `svc.Runner` leaves every neighbouring file
  operation, every Docker and Git call, and the whole audit path on the concrete client. A second
  module would need a second seam, and a third would need a third.
- The `v2` socket vocabulary is four closed frames: `hello` and `services.list` with
  `format: json|plain`, answered with `{status, exit, stdout}`. It cannot express any other
  module's need, and widening it by addition would make one socket speak two generations.

The owner's decision of 2026-12-08 therefore sends the fork's branch nowhere: the upstream patch
is the **general transport seam** approved in `ALX-3052` (`internal/conn`, external `exec`/`sftp`,
one embed mode for one host and one module), not the Services-only runner seam.

## Decision

1. **The extension point is an operation boundary, not a client swap.** `internal/conn` gains a
   `Transport` — `Exec(ctx, ExecRequest) (ExecResult, error)` and `SFTP() FileOps` — where
   `ExecRequest` carries an argv list from `shellx.Command.Args()` (or an already-built `shellx`
   line, standalone only) and an optional stdin, and `FileOps` is `Stat`, `List`, `Read` and
   `Write` with an expected version. File types do not depend on `pkg/sftp`; methods are added by
   a real consumer, never by copying the client wholesale. Standalone davish assembles the
   adapter over the existing `conn.Manager`: ssh and `pkg/sftp` stay underneath, and
   `audit.Runner` remains the single owner of auditing and adapts `Run`/`RunLine`/`RunInput` to
   `Exec`. Consumers migrate by need — `svc`, Docker, Git on exec; Files, Cron, Nginx, Keys also
   on files — and a migrated consumer keeps **no** second path through the client.
2. **The seam's limit is stated, not papered over.** Streaming Logs, the remote Monitor and
   network `Dial` (Browser, tunnels, Ollama) use other semantics. They are not promised through a
   buffered `Exec`: a module that needs them gets an explicit optional capability with
   cancellation, and until that capability is measured the module or action is unavailable. The
   local Monitor reuses `internal/localmon` through `sysmon.LocalSource`, beside `Exec`, not on
   top of it.
3. **One embed mode, unchanged in shape.** `panel --host LABEL --module ID --origin ORIGIN`, one
   private bootstrap-URL line on stdout, one one-shot IPv4-loopback entry, the measured CSP/Host/
   Origin policy and sandbox list, and one closeable Unix socket with a one-shot token. `LABEL` is
   a caption, not an address. What changes is what the loaded page is: the **real module** from
   `frontend/src/apps/registry.ts`, wired to the same Go service the desktop uses
   (`svc.Service.List` for Services), with a fixed host status substituted for the shared server
   list. The separate `services.html`, `panel.css` and the second data export go away — a
   second presentation of one module is the defect this record exists to prevent. `Exec`/`SFTP`
   never reach the browser, and no server list, terminal or sign-in/`sudo` dialog of its own
   appears in the frame.
4. **The bridge speaks `davish-panel-v3`.** One strict protocol with typed forms per operation
   and a closed error set, carrying the operations the mounted module actually calls. A version
   mismatch is refused **before** a URL is handed out — no fallback to `v2`, and the signed
   component manifest pins the same compatibility pair. `nocx` keeps `launcher.go` and the
   bridge's authority model: rights bound to window, session, connection generation and module;
   closing the frame or losing the connection revokes access and cancels work without touching
   the terminal, and never promises rollback of what already ran.
5. **Authority stays with nocx** (AD-6, AD-7, AD-8, ADR-727g63tr, C24). For Services the bridge
   runs exactly two argv lists (`--output=json` and `--plain`), with no shell, no stdin and no
   elevation; the close typed operation is matched to the host helper's own closed set before
   anything runs, and `internal/helper/host`'s refusal of arbitrary argv is not bypassed by a
   string or a general RPC. Files go through `helperfs`, not direct SFTP, and a write waits on the
   existing effect check, confirmation, audit and version check under the `server-panel`
   principal. Secrets, destination addresses and elevation rights never cross the bridge.
6. **The local host is the local helper.** `panelTargetFor` resolves to `discovery.LocalTargetID`
   and that helper runs `systemctl` for **this** machine as the ordinary user — no SSH to
   localhost, no second collector. A machine with a working systemd shows real rows; a missing
   binary or an unsupported manager says so plainly instead of an empty success. `launchd` is not
   added, by the owner's clarification of 2026-12-08.

## Consequences

- **The pair moves together.** `nocx`'s bridge, its tests and `contracts/serverpanel.*.json` move
  to `v3` in the same release as the child that speaks it. Two schemas are never carried in one
  launcher: a `v3` bridge refuses a `v2` child and the other way round, so a nightly pairs them
  or shows the reason.
- **`ALX-3200` (the signed component) pins the pair.** Its manifest compatibility check names
  `davish-panel-v3`; a component built for `v2` is refused before activation, not discovered broken
  inside a frame.
- **The fork's branch is not the patch.** `feat/extensibility-runner-seam` (`5598055`) contributes
  its shared `systemctl` parsing in `internal/svc/svc.go` and nothing structural; it is never sent
  upstream as a whole. The upstream patch is a clean branch from `2hjaito/davish@main` with
  `internal/conn` and the minimum of consumer wiring, one `panel`, the real modules, and neutral
  documentation — no name of ours, no tracker id, no branding or delivery keys.
- **Verification is three-party again**, and it now runs on both host kinds: the real child on the
  local and the SSH host, service rows compared against the host's own `systemctl`, a second
  consumer using the file half of the seam, a refusal for a foreign module or connection
  generation, a close during an operation, a version mismatch, and frame isolation on WKWebView
  and WebKitGTK. Rollback is switching the panel off or reverting the pair as a whole.
- **`ADR-5pfm5ste` keeps its larger claim.** The document in the frame is still davish's, `nocx`
  still only launches it, and the reasons, session binding and frame policy it recorded are still
  the ones in force. What it no longer holds is the vocabulary of the socket and the shape of the
  seam behind it.

## Alternatives rejected

- **Keep the Services-only runner seam and add seams per module.** It was measured working, which
  is exactly why it looked settled; but every consumer keeps its own copy of the transport, the
  audit path keeps its own SSH session, and each new module pays a new seam. The upstream patch
  would then be a patch about Services rather than an extension point.
- **Keep `v2` and add frames.** One socket with two generations is a compatibility surface nobody
  asked for, and it makes the manifest's compatibility check meaningless — the frame would decide
  what version means, after a URL was already handed out.
- **Mount nocx's page over the general seam.** The seam would be exercised by our page rather than
  by davish's real module, so the applet a person sees would still be a second implementation of
  one module.
- **Give the embed mode its own transport instead of `internal/conn`.** Then the patch carries a
  second transport beside the client that ordinary davish uses, and the fork diverges from
  upstream exactly where the upstream PR is supposed to help.
