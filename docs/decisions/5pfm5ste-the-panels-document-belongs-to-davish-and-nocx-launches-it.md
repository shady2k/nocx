# ADR-5pfm5ste — The panel's document belongs to davish, and nocx launches it

- **Status:** accepted (2026-12-07)
- **Date:** 2026-12-07
- **Taken from** `ALX-3120` — the first run that put a real `davish` next to the panel
  (`shady2k/davish@feat/extensibility-runner-seam`, `25ccd49`) and measured what each side
  actually does. Extends ADR-727g63tr (a panel reaches the host only through the helper).
  Supersedes the page-serving half of `PR #1008` and the draft `PR #1009`: `nocx` serving the
  applet document from a loopback origin of its own.

## Context

`docs/milestones/v0-10.md` says the panel shows **davish's** applets and that "we do not
rewrite davish's applets" — the extension point we carry is a launch mode for one host and
one module, and a thin GPL-3.0 fork of davish under its own name. That was the decision; this
record is the consequence of it, measured rather than assumed.

`PR #1008` (merged, `8b51766ce`) built `internal/serverpanel` as a loopback HTTP source that
serves **a page nocx owns** — its own document, its own script, and a narrow RPC answering a
`{services, reason}` snapshot (`PR #1009`, draft, `61491a4f`). Read on its own, the design is
coherent: one origin, one nonce, the measured frame policy.

It is the wrong side of the seam. The real component, built from
`shady2k/davish@feat/extensibility-runner-seam` (`25ccd49`), already does all of it:

- `davish panel --host <label> --module services --origin <parent origin>` serves its **own**
  document on IPv4 loopback, writes **one bootstrap URL to stdout**, and permits framing only
  by the origin it was given (`docs/panel.md` on that branch).
- It authenticates the launcher over an **absolute Unix socket** — `DAVISH_PANEL_SOCKET` with
  mode `0600` in a `0700` directory, plus a fresh 32-byte `DAVISH_PANEL_TOKEN` in the
  environment — with `hello` version 2 (`docs/panel-bridge.schema.json`).
- It asks for exactly one thing: `services.list` with `format: "json"|"plain"`, which the
  launcher must answer by running **one of two fixed commands** on the host and returning
  `{status, exit, stdout}` unparsed. Davish parses, filters, sorts, and draws. If JSON is not
  returned it asks again for plain text.
- Its page is good for one load: a new frame is a new process and a new socket.

So a nocx page and a nocx services RPC are a **second applet** for one input — the same defect
`AGENTS.md` names under "Two surfaces may never own the same input", and the one thing the
milestone rules out in a sentence. Measured on `ALX-3120`: with nocx's page in the frame, the
built davish is launched by nobody, its bridge is spoken to by nobody, and the services the
tab could show would be nocx's reading of `systemctl`, not the applet's.

## Decision

1. **The document in the frame is davish's.** `nocx` never renders the applet, never ships its
   HTML or its script, and never answers a services snapshot of its own. `internal/serverpanel`
   stops being a page host.
2. **`internal/serverpanel` is the launcher.** For one frame it: creates a `0700` directory with
   a `0600` socket path inside it, draws a 32-byte token, starts
   `davish panel --host <label> --module services --origin <serialized parent origin>` with
   `DAVISH_PANEL_SOCKET` and `DAVISH_PANEL_TOKEN`, keeps the child's stdout private, and reads
   the single bootstrap URL it writes there. `serverpanel.bootstrap` returns that URL with the
   measured sandbox list, or a reason — never both. One child per frame; closing the frame or
   losing the connection closes the socket, which makes the child exit.
3. **The bridge answers through the connection's far helper, and nowhere else.** The launcher
   replies to `services.list` by running the two fixed `systemctl list-units` commands through
   the far helper of the SSH session the tab is bound to (ADR-727g63tr): no direct exec, no
   SFTP, no second login. `unavailable` when the connection cannot run it. No command text,
   credentials, host selector or elevation request crosses the socket — the vocabulary is the
   schema's four frames and nothing else.
4. **The panel is a fact of the connection, so `serverpanel.bootstrap` names the session.** Its
   params gain the session binding (`{session, module}`); the draft's params schema claimed the
   origin belonged to the window and that passing a session would make the method a second owner
   of the tab's identity. That held while the page was nocx's and answered from the window; a
   launcher must know which connection's helper runs the command, and the tab's identity is
   decided by the renderer before it asks. This is a protocol change and gets its version bump.
5. **The reasons are the panel's own, and davish missing is one of them.** `helper required`
   stays. `tool missing` belongs to the applet now (it reads `systemctl` itself once the command
   runs, and reports exit 127 on its own page); `davish not installed` is the new reason nocx
   gives, because starting a missing child is not a host fact and must not read as an empty
   list.

## Consequences

- `PR #1009` is re-scoped, not extended: the page (`internal/serverpanel/page.go`), the script
  route, the `rpc` route and the `Snapshot`/`SetServices` surface are removed; the launcher and
  the bridge take their place. The loopback `Source` from `#1008` is unwound as part of that.
- The frame policy the spike measured (`frame-ancestors wails://localhost`, `no-store`,
  `sandbox="allow-scripts allow-same-origin allow-forms"`) is now enforced by davish for
  davish's own document; nocx passes its origin and keeps the sandbox list on the frame element.
  A policy nocx cannot enforce is not a policy it should restate — the sandbox list stays ours
  because the frame element is ours.
- Verification becomes a three-party check, and `ALX-3120` is where it runs: nocx launches the
  real child, davish draws the host's services through the bridge, `systemctl list-units` on the
  host is the truth compared against, and no secret and no second SSH connection exists.

## Alternatives rejected

- **Keep nocx's page and translate its answer.** It works on a test host and produces two
  applets for one module: the fork's own page becomes dead weight, and the panel would need a
  second implementation of every module the milestone adds. Rejected as the "second surface"
  defect.
- **Point the frame at davish without the bridge.** Davish would have no way to run anything —
  it must not open its own SSH connection (ADR-727g63tr §4), so a panel without a bridge is a
  panel that can only say it has nothing to show.
- **Let the bridge pass command text through.** It removes the fixed-command restriction that
  makes the socket safe, and turns a narrow seam into a remote executor with a token in the
  environment.
