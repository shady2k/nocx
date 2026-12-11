---
title: nocx — High-Level Architecture
status: final
created: 2026-07-20
updated: 2026-07-20
---

# nocx — High-Level Architecture

## Overview

nocx is a local-first terminal that pairs a Ghostty-grade rendering engine with Tabby-style SSH ergonomics, delivered as a macOS desktop app for MVP. It is built as **one Go core** (PTY, SSH, session, config) decoupled over a WebSocket transport from a TypeScript frontend that paints the session runtime's screen frames with its own cell model and painter ([ADR-0072](decisions/0072-xterm-is-removed-first-and-the-interval-record-follows-the-cell-model.md); xterm.js, [ADR-0001](decisions/0001-xterm-js-as-vt-frontend.md), remains only as the invisible input layer until `nocx-zg3k3.8`), hosted by a **Wails v3** desktop shell that embeds the backend locally. The paradigm is **modular, layered, interface-first with dependency injection**: every module lives behind an interface, depends on abstractions, obeys SRP, and is wired at a single composition root — so any module is trivially replaceable and the same core can later serve a web target and a remote…

## Solution strategy

- **Two WebSocket planes.** Separate terminal data from typed control.
  In practice: The binary plane carries only terminal frames and structured input. Raw PTY bytes and JSON stay outside it. JSON-RPC carries only typed control operations and facts. Bulk file uploads use a separate `POST /upload/{ticket}` route and require no new WebSocket `msg-type`.
  The local agent sudo design routes password replies through a host-owned, one-use ticket bound to the approved attempt and its renderer connection. The ticket delivers the password to sudo through askpass, outside the terminal stream.
  Carried by: [AD-1](#architectural-decisions), [ADR-0036](decisions/0036-an-http-upload-route-beside-the-websocket.md), [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md), [ADR-tjxv83z6](decisions/tjxv83z6-a-sudo-password-travels-one-host-owned-ticket-and-the-boundary-is-the-uid.md)
- **One Go core.** Share the same Go core across targets.
  In practice: Build the desktop backend, web server and remote helper from one Go codebase. Hosts embed or serve the core without reimplementing product logic.
  Carried by: [AD-2](#architectural-decisions)
- **Thin, replaceable Wails v3 shell.** Keep the desktop shell replaceable.
  In practice: Wails handles windows, the WebView and OS integration only. Keep product logic portable and outside the shell.
  Carried by: [AD-3](#architectural-decisions)
- **One owner for SSH connection facts.** The backend owns connection facts and actions.
  In practice: Build SSH on `golang.org/x/crypto/ssh` with a reference-counted connection pool. The backend connection manager behind `Carrier` alone owns connection actions and facts, including dialing, liveness, closing, exit cause and the panes that share a connection. Use `x/crypto/ssh` only inside the transport, except to read key formats. The client displays the backend's answers.
  Carried by: [AD-4](#architectural-decisions), [ADR-ba6xet1b](decisions/ba6xet1b-a-connection-fact-has-one-owner.md)
- **Two tiers of shell integration.** Keep baseline shell integration available without remote installation.
  In practice: Tier A provides baseline OSC 7/133 integration wherever no helper is installed, with no remote installation. Tier B uses a cross-compiled Go helper installed with user consent. The helper owns the PTY and replaces Tier A delivery on that host, while baseline capabilities remain available without installation.
  Carried by: [AD-5](#architectural-decisions)
- **One owner for terminal state.** The session runtime owns terminal state.
  In practice: The VT emulator in `sessionruntime` owns screen state, modes, live scrollback and typed observations. The renderer owns layout, painting, selection, accessibility and IME, with no second VT parser. Only the authenticated channel and process exit have authority over lifecycle and waves. Terminal bytes and the grid never have that authority.
  Carried by: [AD-6](#architectural-decisions), [ADR-0024](decisions/0024-authenticated-shell-integration-channel.md), [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md)
- **Authoritative server session ID.** The server owns the authoritative session identity.
  In practice: Each pane has one active PTY or SSH channel and may hold parked sessions beneath it. The server assigns the authoritative `sessionId` or adopts the ID assigned by the helper. Control operations run FIFO per session. Every operation has a catalog declaration with a finite lifetime. Closing revokes the ID before waiting for the process to exit.
  Carried by: [AD-7](#architectural-decisions), [ADR-8eej3e66](decisions/8eej3e66-every-operation-is-catalogued-with-its-lifetime-and-busy-is-not-an-answer.md)
- **Interfaces at boundaries and manual dependency injection.** Wire modules through interfaces in one composition root.
  In practice: Modules depend only on interfaces and are wired by hand in one composition root. Express variation through an interface method or a caller-supplied policy, with no mode flags or `switch` branches inside implementations.
  Carried by: [AD-8](#architectural-decisions)
- **Recovery from one revision.** Recover from a consistent snapshot at one revision.
  In practice: On attach or reconnect, the client receives consistent cards and a live frame at the same revision `R`, then changes after `R`. Recovery needs no raw-byte replay or screen reset.
  Carried by: [AD-9](#architectural-decisions), [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md)
- **Bounded, fair delivery in three classes.** Bound delivery fairly per session and distinguish three delivery classes.
  In practice: Apply limits and fairness per session. Ingest and ledger delivery are lossless and ordered, screen frames can coalesce, and effects are delivered at most once per `EffectID`. Only the helper's output window can discard old bytes, and the product explicitly reports the gap. An overflowing row stream ends the current block as `incomplete`.
  Carried by: [AD-10](#architectural-decisions), [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md), [ADR-0075](decisions/0075-an-overflowing-row-stream-ends-the-block-in-flight-incomplete.md)

## Component Diagram

```mermaid
graph TB
    subgraph host["Host (swappable)"]
        wails["Wails v3 desktop shell<br/>(WKWebView, embeds backend) — MVP"]
        webhost["Web host<br/>(same core serves FE + WS) — Phase 2/3"]
    end

    subgraph fe["Frontend"]
        terminal["terminal<br/>(cell model + painter;<br/>xterm.js as input layer)"]
        ui["ui<br/>(tabs, config, menus)"]
        ipc["ipc<br/>(WS client)"]
    end

    subgraph core["Go core (one binary, multi-target)"]
        transport["transport<br/>(WS server, session mux)"]
        session["session<br/>(registry, lifecycle)"]
        pty["pty<br/>(local shells)"]
        ssh["ssh<br/>(x/crypto/ssh, conn pool)"]
        config["config<br/>(settings, themes, vault seam)"]
        shellint["shellintegration<br/>(OSC 7/133 substrate)"]
    end

    remote["nocx-helper<br/>(execution host: PTY, git, fs, completion)"]

    wails -.embeds.-> core
    webhost -.serves.-> core
    fe <-->|"WebSocket<br/>(binary data plane + JSON-RPC control)"| transport
    transport --> session
    session --> pty
    session --> ssh
    session --> shellint
    core --> config
    ssh -.->|"scp + metadata feed"| remote
```

## Data Flow

```mermaid
graph LR
    key["Key / text / paste"] --> intent["renderer: structured session.intent"]
    intent --> tp["transport: JSON-RPC control plane"]
    tp --> sess["session I/O owner"]
    sess --> io{"local or remote?"}
    io -->|local| ptyw["pty: input / output"]
    io -->|remote| sshw["ssh channel: input / output"]
    ptyw --> rt["sessionruntime: one VT emulator"]
    sshw --> rt
    rt --> frame["transport: binary session.frame<br/>(ADR-0073)"]
    frame --> paint["cell model + painter:<br/>paint the live grid (ADR-0072)"]
    rt --> effect["transport: JSON-RPC session.effect<br/>typed effects and observations"]
    effect --> app["ui / app layer"]
    app --> act["actions: copy-folder-path,<br/>duplicate-tab-in-cwd<br/>(routes on originating session)"]
    app -.->|"feeds open{cwd}"| newtab["ipc: open{...} JSON<br/>(new / duplicated tab)"]
    newtab -.-> tp
```

Raw terminal bytes and raw marker sequences never cross the WebSocket as text. The backend emulator emits only explicitly supported, schema-checked `session.effect` values, including cwd, recovery sighting and promptBoundary; they may drive UI actions or the next `open{cwd}`. The renderer does not parse the stream, and a marker never grants lifecycle authority (AD-1, AD-6, ADR-0081).

Frame publication reads styled screen rows once through the runtime's locked snapshot
construction, keeping geometry, cursor, buffer identity, modes, title and cwd at the same
revision. It does not extract the unused text `Screen`; public `Snapshot` and commit
checks add that text through the existing reader, preserving spacer and blank trimming.
An unreadable screen still produces no new frame, never a partial one.

Ghostty history reads reuse temporary cell-facts and UTF-8 buffers only within
one locked range read, departure capture or pre-erasure capture. Returned rows
own their cells and grapheme strings; they never borrow this scratch. No buffer
is retained as a terminal-wide cache, and the existing grapheme-growth ceiling,
read-error boundary and row-stream budgets remain unchanged.

## Module Map

**Backend (Go core)** — one interface, one responsibility each:

| Module             | SRP responsibility                                                                                                                                                                                              |
| ------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `pty`              | Spawn and manage local pseudo-terminals; stream their I/O.                                                                                                                                                      |
| `ssh`              | Establish and manage SSH connections/channels via `x/crypto/ssh`, honoring `~/.ssh/config`; own a **ref-counted `ssh.Client` connection pool** keyed by host+identity (channels multiplex over one connection). |
| `session`          | Own session lifecycle; act as the registry mapping session-id → one PTY/SSH channel + one goroutine. Owns the **channel**; references (never owns) a pooled `ssh` connection.                                   |
| `transport`        | Serve one WebSocket per client; multiplex sessions; carry the binary data plane (PTY I/O) and the JSON-RPC control plane; enforce reconnect replay (AD-9) and backpressure (AD-10).                             |
| `config`           | Load/persist settings, themes, keybindings, tab-restore; house the Phase-2 vault seam.                                                                                                                          |
| `shellintegration` | Provide the OSC 7/133 substrate contract (Tier A shell hooks; Tier B helper-hosted in-memory delivery).                                                                                                         |

The pure `toolendpoint/panebind` contract owns the tool bearer's wire format and
private MCP environment name. Shell staging renders that name into the private
launch configuration; `mcpstdio` reads it without depending on shell-launch
composition, preserving the bridge's no-child-process boundary
(amended 2026-10-22, nocx-sd8uk.1.1, ADR-0099).

**Frontend**:

Live and retained-output painters follow pane visibility, not keyboard focus
(`nocx-4y8mb`, `nocx-aqrem`). Hidden terminal panes continue accepting frames and
stored-row artifacts, advancing cursors, and processing correlated effects,
title/cwd, selection invalidation, buffer transitions and history/reflow bookkeeping.
Command completion reads accepted stored rows, independently of their presentation.
Hiding cancels the live painter's pending animation callback; retained rows, notices,
and font measurement/repaint wait until the pane is shown. Showing paints the latest
accepted state. Visible unfocused splits still paint.

Stored-row reads are pages, not whole bodies: one entry-id index names the block
element or live record, the loader asks for the stream rows in and around the
viewport, and the painter reserves height from the artifact's retained runs so a
page never moves it. A refused read waits and retries through the connection's
priority queue; a restored element and a live record take the same settle door
(ADR-y45sp41c, ADR-8rt54tx2).

Retained output reconciles rows by ledger position and compact contents, preserving
unchanged row DOM and invalidating painted rows when geometry or palette changes.
Output and notices are inserted before the stationary live region: appending output
must not move the focused input or manufacture blur/focus intents (`nocx-nxww4`).
Actual focus changes and live-region ownership changes retain their existing behavior.

| Module     | SRP responsibility                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| ---------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `terminal` | Paint the screen the session runtime sends: a passive cell model of its frames and the painter that draws the live grid from it ([ADR-0072](decisions/0072-xterm-is-removed-first-and-the-interval-record-follows-the-cell-model.md), `nocx-zg3k3.2`). xterm.js stays only as the invisible input layer — it parses the bytes for input encoding and surfaces OSC events via `parser.registerOscHandler`, and paints nothing — until `nocx-zg3k3.8` removes it ([ADR-0001](decisions/0001-xterm-js-as-vt-frontend.md)). |
| `ui`       | Render tabs, menus, config, and map OSC/cwd events to user actions. Built on **SolidJS** ([ADR-0012](decisions/0012-solidjs-as-the-application-ui-layer.md)); it creates an empty host for `terminal` and never renders into it.                                                                                                                                                                                                                                                                                        |
| `ipc`      | Speak the WebSocket protocol: binary data plane (PTY I/O) + JSON-RPC control plane; ack received byte-offsets (AD-9).                                                                                                                                                                                                                                                                                                                                                                                                   |

On `session.frame` intake, the client cell model decodes each row's Unicode
positions and marks once, validates the whole frame, and reuses those positions
to build its immutable cell snapshot. That intermediate data belongs to one
`apply` call, not a cross-revision cache. A refused frame leaves the installed
snapshot unchanged.

The Ask composer uses the pane as the transcript anchor and the active chat as
the assistant's conversation identity. Starting a new chat replaces that identity
and preserves the terminal transcript. The first answer text establishes the
conversation's model pin, as specified in
[ADR-96sxxacd](decisions/96sxxacd-the-ask-composer-can-start-a-new-chat.md).

Whether the assistant can answer is the agent's own answer, never a second
opinion about it: a model is ready when the agent process that will run the turn
offers that exact model in its catalogue, and a model it does not offer is not
offered to the person either. A subordinate check that builds its own registry
(this product once asked `pi auth check` beside `pi`'s RPC catalogue) can refuse
what the answering process accepts — an extension-registered provider is the
ordinary case — so it is not consulted
([ADR-h2r2thr7](decisions/h2r2thr7-pi-readiness-is-the-rpc-catalogue-it-already-answered.md)).
The catalogue is cached per agent and asked again when a surface that can see a
person's change opens, which is what makes a model added to the agent appear
without a manual refresh.

## Architectural Decisions

All decisions below are **[ADOPTED]**. Each carries stable IDs; do not re-litigate.

**AD-1 — Decouple frontend/backend over a WebSocket transport.**

- Binds: all frontend↔backend communication.
- Prevents: shell-locked IPC that blocks a future web version; and a heavyweight transport abstraction (e.g. socket.io) whose unbounded buffering fights AD-10 backpressure and whose Go server ports lag the protocol.
- Rule: one WebSocket per client, split into two planes; sessions multiplexed by server-assigned session-id. Wire format is explicit:
  - **Data plane** (PTY I/O) = raw **binary** frames: `1-byte version || 1-byte msg-type || 16-byte session-id || payload`. PTY bytes are **never** wrapped in JSON/JSON-RPC — base64 + parse overhead would dent the hero rendering perf.
  - **Control plane** = **JSON-RPC 2.0** over text frames: `open`, `close`, `resize`, acks, and connection management as JSON-RPC requests & notifications; the server returns the authoritative `sessionId` in the `open` result (see AD-7). Chosen over socket.io — proven LSP/gopls precedent, agent-familiar, no buffering/abstraction fighting AD-10.
- Raw PTY bytes and OSC/VT marker sequences never cross the control plane. The backend session emulator may publish explicitly supported observations as schema-checked `session.effect` notifications (ADR-0081); no raw marker or recovery nonce crosses.
- **Ledger facts may cross the control plane; raw bytes may not** (amended 2026-08-02, nocx-m64b, nocx-rtg0.13). A completed command may be represented by explicit, schema-checked JSON-RPC records such as `history.record`; those records carry typed facts, never a byte stream for a second parser. The session runtime owns VT state under AD-6, and its supported terminal observations cross only through their typed contracts (ADR-0081). Raw PTY bytes are never wrapped in JSON, raw OSC/VT sequences never cross, and no frontend-derived fact may carry or reconstruct terminal output (ADR-0008).
  - **Presentation requests may cross too** (amended 2026-08-14, ADR-0047, nocx-uz7f). The enumeration above is extended from facts about a completed command to **presentation requests**: a parsed, expressly registered terminal sequence by which a program asks nocx to present a message (OSC 9, OSC 777). The test above is unchanged and still governs. What this is not: a program may ask, and it never chooses where the message goes — ADR-0047 binds every such record with the destination, provenance, trust-class, secret-bearing-URL and retention rules, and no program-initiated effect may cross without them.
  - **Bulk file bytes travel beside the two planes, not on them** (amended 2026-08-21, [ADR-0036](decisions/0036-an-http-upload-route-beside-the-websocket.md), nocx-9le.5.16). The bytes of a file being uploaded to the host a tab is connected to are carried by a streamed `POST /upload/{ticket}`, served by the same loopback listener and the same mux as the WebSocket but on a connection of its own, and authorised by a single-use ticket in the request path rather than by the subprotocol capability token a `POST` cannot present. It is off the socket because an upload multiplexed onto it would compete with PTY output for one TCP stream and one read loop, and would need a client→server credit scheme invented for it. The control plane still owns the transfer — `files.upload` mints it, authorises the destination, and reports progress and completion — and the route carries a body and nothing else. What this is not, so it is not a general "the backend also speaks HTTP" seam: PTY bytes never leave the binary data plane and no msg-type is allocated for an upload, control messages never leave the JSON-RPC plane, and nothing further may be added to this route without its own ADR.
  - **Resize contract**: `open` MUST carry initial `{cols, rows, xpixel, ypixel}`; `resize` carries the same shape; the PTY/SSH channel is created at that size — **never spawned-then-resized** (avoids the reflow flash that dents the rendering promise).
    - The renderer delivers the pane box during mount and measures the shared font probe before a fresh `open`, without waiting for a screen frame (amended 2026-10-22, nocx-l6m6i). Terminal-owning display modes keep that invisible probe measurable. Adopted sessions retain their accepted grid until the existing resize path commits a replacement.
  - **Forward-compat**: the version byte AND a reserved `metadata` msg-type are allocated now, so the Phase-2 Tier-B helper feed can ship without a wire break.
  - Security invariant for when web ships: auth token + bind-to-localhost by default.
  - **The data plane stops carrying raw PTY bytes, in both directions** (amended 2026-09-12, [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md), nocx-g5p8c). The session runtime owns the emulator (AD-6, amended the same day), so outbound the data plane carries **frames** — the cells that changed, the cursor, the committed geometry — and inbound it carries **structured input**: a key event, text, a paste, a mouse event, a focus change. A frame of cells conveys nothing about `DECCKM` or bracketed paste, so a client that encoded its own keys would send differently encoded input while the screen looked correct; encoding moves to where the modes live. **The two-plane split is untouched** — the data plane is still binary, still `version || msg-type || session-id || payload`, still never JSON, and the control plane is still JSON-RPC 2.0. What changed is what the payload MEANS, not the shape of the socket. The delivery promise over those frames is AD-10's, and it changed too.

**AD-2 — Go backend service as the one core.**

- Binds: PTY, SSH, session, config, shell-integration logic.
- Prevents: language fork between desktop and web; logic duplicated per host.
- Rule: one Go codebase produces multiple build targets (desktop backend, web server, remote helper); hosts embed or serve it, never reimplement it.

**AD-3 — Wails as the desktop shell, thin and swappable.**

- Binds: desktop packaging and the embedded WebView (WKWebView on macOS).
- Prevents: business logic migrating into the shell, where it cannot be reached by the web or remote targets.
- Rule: shell stays a thin, swappable host; tabs and splits are in-window.
- **Version: v3** since `8004fd72` (`nocx-mgbjx`). This AD previously named v2 and permitted a migration on one condition — "migrate to v3 only if multi-window is required" — and that condition fired: v2's runtime has no window-creation call at all, every function being `Window*` acting on the single window. The AD was followed, not overridden. The move cost two Go source files and their tests, because AD-1 had already made the backend a WebSocket server and left the shell showing a window and supplying three OS conveniences; the work was in the build pipeline, which v3 restructures entirely (`wails.json` gives way to generated build assets, and the release workflow assembles the macOS bundle itself where v2's CLI did it).

**AD-4 — SSH built on `golang.org/x/crypto/ssh` (foundation-first).**

- Binds: all SSH connection handling.
- Prevents: a spawn-`ssh` MVP that would need rewriting for the Phase-2 vault/profiles.
- Rule: SSH sits behind a clean interface; validate a destination before any `ssh -G` or connection-resolution subprocess can parse it; honor `~/.ssh/config` via a config parser (e.g. `kevinburke/ssh_config`); SFTP via `pkg/sftp` later; the vault injects credentials through this library. The `ssh` module owns a **ref-counted `ssh.Client` connection pool** keyed by host+identity: channels multiplex over one connection, and the connection closes with the last tab that references it — preserving connection reuse and Phase-2 vault credential caching.
- **A fact about a connection has one owner, and a check refuses a second** ([ADR-ba6xet1b](decisions/ba6xet1b-a-connection-fact-has-one-owner.md), `nocx-oalo1.3.4`). The dial, the liveness, the closing, the exit cause, the identity and the panes that share a connection are the backend connection manager's answers, behind the `Carrier` interface (ADR-akhhb098, [design §5.1](../.internal/specs/2026-11-06-ssh-foundation-design.md)); no package outside the transport speaks `x/crypto/ssh` except to read a key format, and the renderer draws the backend's answer rather than deciding, opening or reconnecting. `.githooks/check-connection-owners.mjs` enforces the Go half against a baseline that may only shrink, and `npm run lint` the renderer's: `frontend/lint-fixtures/connection-owners.mjs` refuses a new place in `frontend/src` that matches an error's or a refusal's text, subscribes to a connection notification, opens or reconnects a session, or mints a loss, against a baseline that may only shrink too (`nocx-oalo1.3.5`). **A shell the person's own `ssh` forked is one of those facts, and the owner publishes it without a guess** (`nocx-btsii`): a re-adoption the daemon's launch record proves publishes `plain` — with the cause the durable row recorded, or no cause when the row recorded none. A live shell whose transport is unknown still needs an explicit observation ([ADR-31s960fj](decisions/31s960fj-a-readopted-shell-publishes-what-is-known-and-never-a-guess.md)). After an SSH rebind fails, the pane driver retries the binding and publishes `reconnecting`. If the retry budget expires, it offers to restore the binding through `pane.reconnect` while the shell remains registered ([ADR-fxjk42zw](decisions/fxjk42zw-recover-the-binding-of-a-surviving-ssh-shell.md)).
- **A healthy connection may carry one offer that is not a failure** (`nocx-oalo1.8.4`, [ADR-bdq2sbjy](decisions/bdq2sbjy-a-connected-panes-second-press-opens-a-shell-with-blocks.md)). `pane.connection`'s `reconnect` is the shell retry when `shellFailure` is present (`endsShells` is `0`), and the open order's proved shell when `attempt {shown: "plain", candidate: "ready"}` is (then `endsShells` is at least `1`). [ADR-78a914cc](decisions/78a914cc-switch-to-blocks-adopts-the-ready-shell.md) makes the press adopt that candidate through the pane swap. The two are mutually exclusive because the first requires `shellFailure` and the second forbids it; the press is `pane.reconnect` with the offer's epoch, and the renderer draws the button the backend's answer supports and decides nothing (ADR-ba6xet1b, ADR-727g63tr).
- A config-named encrypted key can ask for a passphrase during its pane open. The coordinator binds the question to the live attempt and retires it when the pane or open ends. See [ADR-zb1e12cx](decisions/zb1e12cx-a-config-named-keys-passphrase-is-asked-for-one-attempt.md).

**AD-5 — Two-tier shell-integration substrate.**

- Binds: cwd/prompt/block metadata and the features that consume it.
- Prevents: coupling MVP features to a remote-install requirement.
- Rule: Tier A = OSC 7/133 markers via shell hooks (zero remote install; local + over SSH) remains the substrate wherever no helper is installed; Tier B = a consented cross-compiled Go helper that spawns the shell, owns its PTY and delivers the same hooks in-memory on a helper-installed host, replacing Tier A's delivery there.
  - The OSC-7 cwd event payload = `{host, path}` (percent-decoded). Ownership: the **backend** owns "local vs remote + host" and validates the host; the frontend only supplies the desired path.
  - Fallback: when the shell emits no OSC 7, cwd falls back to `$HOME` — **surfaced to the user, not applied silently.**
  - Tier A shell hooks emit OSC 7/133; the session runtime owns parsing and publishes only typed, validated observations. The renderer does not parse the byte stream (ADR-0066, ADR-0081).
  - Helper-hosted Fish retains native startup, universals, history and prompt functions (amended 2026-10-22, nocx-sd8uk.1.1, ADR-0099); the existing helper adapts its private I/O to the same authenticated lifecycle channel. Unverified startup remains conventional rather than receiving private activation. Helper-less remote Fish has no enhanced TCP adapter. See [ADR-0099](decisions/0099-fish-keeps-native-startup-and-the-helper-adapts-its-private-io.md) and [ADR-0100](decisions/0100-a-darwin-blocking-channel-write-has-an-owned-killable-writer.md) for Darwin's bounded write mechanism, which never changes the surviving socket's flags.
  - Authenticated prompt readiness can retain an unresolved app attempt (amended 2026-10-22, nocx-sd8uk.1.1, ADR-0099). If the same bound attempt returns to running, its existing live presentation is restored without opening or binding a second block; readiness and execution lifetime are distinct. Revealing that ready composer does not reclaim the keyboard from a control while its bound attempt remains open. When a delayed start hides the focused composer, the existing terminal input owner receives its keyboard without a pointer click. Authenticated completion retains the ordinary focus hand-back to the prompt.
  - The current live block reconstructs the logical input span before its accepted output anchor, including soft wraps and explicit newlines (amended 2026-10-22, nocx-sd8uk.1.1, ADR-0099). The existing whole-command repaint guard still owns whether that span is shifted out; a physical-row suffix is not the whole command.
  - **Where the running block's output starts is the backend's answer, and a repaint above it is not a boundary** (amended 2026-11-12, `nocx-peg8e.1.1`, [ADR-23dn5775](decisions/23dn5775-only-backend-lifecycle-facts-author-command-blocks.md)). The backend publishes the running interval's live output cut on `block.outputStart` and refreshes it when a program repaints rows above the interval's own start — procps `top` on a terminfo that keeps it on the primary screen homes the cursor to row zero and paints the whole screen, history included — so the running card shows the program's screen instead of clipping it at the first anchor the window saw. `fromRow` still names the interval's one ordered start; only the absolute screen row moves, and it moves up only while the interval owns those rows. What the renderer may not do, and no longer does, is read a boundary out of the grid: a cursor above the block's start, a repaint, a command-like suffix or a screen seam neither opens, displaces nor settles a block, which only the authenticated lifecycle event does ([ADR-0074](decisions/0074-a-command-boundary-is-settled-by-an-event-never-by-a-timer.md), extended by ADR-23dn5775).

**AD-6 — Single-owner state ownership.**

- Binds: where terminal vs. session state lives.
- Prevents: dual-ownership drift and byte-stream sniffing in the backend.
- Rule: the per-session VT emulator in `sessionruntime` owns terminal and render state, including modes and supported OSC observations. The renderer owns layout, painting, selection, accessibility and IME, and sends structured intent. There is no second renderer-side VT parser. The emulator may emit explicitly supported, typed observations, but terminal bytes never create lifecycle or execution authority; the authenticated channel remains the lifecycle authority (ADR-0024, ADR-0066, ADR-0081).
- Amendment, [ADR-0009](decisions/0009-dom-scrollback-with-explicit-cell-geometry.md): **the SCROLLBACK is not xterm's.** When a command ends its rows are serialized into a frozen block and leave the grid, and from that moment the DOM owns their presentation and their selection. This has been true since 2026-07-24 and this line said otherwise until 2026-09-05 — long enough for a design review to reason from it and reach the wrong product. Single ownership still holds; the owner changes at the freeze. Which layout the frozen half uses is ADR-0009's subject, not this invariant's.
  - **Historical conditional dependency, retired by ADR-0066 and clarified by ADR-0081:** xterm.js used to parse OSC 7/133 in the renderer; the session runtime now owns the VT parser and sends supported observations as typed effects.
  - **One read, and it is a framing we wrote — not the byte stream's meaning** (amended 2026-08-20, `nocx-m8jwn`, [ADR-0024](decisions/0024-authenticated-shell-integration-channel.md) decision 1's second carve-out, the integration-delivery-carrier design §5.5). Before an integrated remote session has a shell, nocx's own bootstrap program — a loader the backend wrote and sent as the remote command, holding stdin and stdout on the PTY and nothing else — is the only thing on the far end of that stream. In that interval, and in no other, the backend MAY read a **closed set of fixed-prefix, length-framed tokens it defined itself**: the loader has taken the terminal and may be written to, stage-1 is loaded and may be handed its frame, and exactly one terminal outcome. The interval opens where nocx commits to the bootstrap on that session — for a connection nocx dials, before the exec request is written; for a wrapped typed `ssh`, when multiplex ownership is proven, so the user's own host-key and password prompts are never inside it — and closes at that one terminal outcome, after which the reader is closed and never reads that session again. Recognised tokens are consumed at the reader, ahead of the AD-9 replay ring, so offsets and replay stay consistent; every other byte of the window is forwarded unchanged. **The mechanism this AD exists to protect is untouched, and this is not a general licence:** this bootstrap reader remains limited to the closed set and interval above; the separate session emulator's terminal parsing is governed by ADR-0066 and ADR-0081, and neither parser creates, authenticates, completes, revokes or assigns status to a lifecycle attempt — that authority is the authenticated channel's (ADR-0024 decision 2) and stays there. What makes this safe is the **window**, never the prefix: inside it there is no shell, no user program and no user keystroke, so the only writer other than our own loader is a process that can already write the session's terminal and is therefore already in a position to read the same bytes; outside it there is no reader at all, so a captured token replays into nothing. A read that needs the stream to **mean** something — a marker, a prompt, a filename, a program's output, anything a user or a third party wrote — is refused by this bullet and not permitted by it.
  - **A live grid for an enrolled pane, and it does read the stream's meaning** (amended 2026-08-25, `nocx-szb40.2`, measured in [ADR-0041](decisions/0041-x-vt-as-the-backend-emulator.md)). **This one crosses the rule above; the bullet before it does not, and the difference is the point.** That carve-out reads a framing _we_ wrote and interprets nothing. This one maintains a full VT grid in the backend and derives meaning from what an application drew — precisely what this AD forbids and what [ADR-0002](decisions/0002-native-tabs-no-embedded-multiplexer.md) closed twice. It is permitted because ADR-0002's own revisit trigger has fired: a session that survives the client process entirely is now a product requirement (`nocx-22k1c`, `nocx-eidfb`, `nocx-dkawo`). The containment is not that the backend interprets less. It is the **interval** and the **two powers**, and nothing else is doing any work.

    **The interval, and what opens it.** A grid exists for a pane that has been **explicitly enrolled for observation** by a control-plane call naming that pane, and for no other pane. Enrolment is an act, never an inference: nocx does not decide a pane deserves a grid because its title looked like an agent, because that has no upper bound and no audit. A participant in a wave is one producer of such an enrolment and, at the time of writing, not the only one — a person starting an agent in a pane is another. The interval opens at enrolment, over a process nocx **launched**, so the grid starts at byte zero and never infers state accumulated before it was watching; it closes when that pane's record becomes **durably terminal** or the enrolment is withdrawn, at which point the grid is discarded and the pane is never read again. A pane nocx **adopted** rather than launched has no byte-zero guarantee: its state is `unknown` until a full repaint has been observed, and `unknown` refuses every power below. An unenrolled pane has no backend grid at any point, and its indicator stays where it is today (`frontend/src/agent-status.ts`).

    **The act, named (amended 2026-08-25, `nocx-szb40.5`).** The control-plane call is the `agent_enrol` / `agent_withdraw` pair on the authenticated channel of [ADR-0024](decisions/0024-authenticated-shell-integration-channel.md) decision 2 — [the protocol §15](lifecycle-protocol.md#15-agent-enrolment-the-interval-a-backend-grid-lives-in) — sent by an agent wrapper in the shell-integration bundle, which brackets the agent it runs. It is on that channel and not a socket of its own because a second socket would be a second authenticator for one trust decision, and because the per-epoch capability lives in the integration script's text and never in the environment, so nothing a shell merely spawns can authenticate at all. The interval therefore has two ends that do not depend on each other: the wrapper's withdrawal when the agent returns, and the backend's own withdrawal when the session's output ends, which covers a wrapper that was killed rather than returning. **The grid follows the pane's geometry** for the life of the interval, from the pty's own resize path — both powers below are positional, so a grid left at the size it was enrolled at does not answer about a stale screen, it answers about a screen that never existed.

    **The two powers, exhaustively.** Inside that interval the grid MAY decide exactly two things: **(1)** whether nocx may write into this pane — the refusal in `nocx-dkawo.1`, where anything but a positively identified `free_text` receives nothing at all; and **(2)** what the pane's activity indicator shows. That is the whole list, and it does not grow with the number of enrolled panes.

    **What it may never decide, and this is not a general licence.** The grid may not open, complete, alter or assign status to a **wave state**, a **lifecycle attempt**, or an **execution attempt**. That authority is the authenticated channel's ([ADR-0024](decisions/0024-authenticated-shell-integration-channel.md) decision 2) and process exit's, and stays there — a fact a participant _declared_ and a fact the PTY _reported_ are the only things that move a wave. The grid may not reach a network destination: an inference from stream content is `internal/notify`'s `heuristic` trust class, which the routing table refuses to give a sink that leaves the machine. The renderer remains the single owner of the user's VT state, scrollback and OSC handling; this grid is a second, private reading for observation only, and nothing derived from it is shown to the user as their terminal or persisted as their history. The backend still parses no OSC and no VT **for any pane that is not enrolled**, and enrolment is bounded by an explicit call rather than by a guess about what a pane is running.

    **What makes it safe is the window and the two powers, never the parser.** Being wrong here costs a refused keystroke or a mislit dot — both recoverable, both visible. It cannot cost a false completion, because completion is not one of the two. If a future reader wants a third power, that is an amendment to this bullet and not an extension of it.

    **The first power has a second case, and the reading may reach the session that holds the pane** (amended 2026-09-11, `nocx-f545a.1`, [ADR-0064](decisions/0064-a-pane-that-is-read-may-be-answered.md)). The powers are still **two**; one of them now has two cases. nocx may write into an enrolled pane when the pane is a positively identified `free_text`, and what is written is then arbitrary text — unchanged; **or** when the pane is a **positively identified menu**, and what is written is drawn from the **closed set of keys that menu offers**: move the selection, confirm it, dismiss it, and nothing else. The selection is named by **the option's own text as the screen drew it** — never a key, a row number or a coordinate — because nocx turning a name into a key is what keeps the set closed, and the frame is re-read immediately before the write, so the identification that authorises it is the one taken microseconds before rather than the one a caller saw. Beside that write, two READS may cross to a session holding a live delegation over that participant, and to no other caller about no other pane: what the pane is, with a menu's question and options as drawn; and the pane's screen as rows of text, through the SAME projection `agent.emitting` already renders and persisted nowhere. **A person's own pane is not readable this way by anybody** — the delegation points one way and this permission points with it. What is still refused is the whole of the paragraph above, restated because an addition is where a reader looks for the limits: a menu answer moves **no** wave state, lifecycle attempt or execution attempt; nocx **never** chooses an option itself, not on a timeout and not to unblock a spawn; and a pane's own agent may not answer its own menu. The safety argument is re-made rather than inherited, because a keystroke into a misread dialog is not a refused keystroke: it rests on the identification, not on the consequence — nocx sends a key only where it has positively identified a menu **and** the key is one that menu itself offers, so being wrong means the menu was misidentified rather than that a keystroke went somewhere unbounded. ADR-0064 also records what this costs and why it was taken anyway: a coordinator is a model, so a screen handed to it leaves the machine, which is why the boundary is the delegation and not "any enrolled pane".

  - **UI-layer corollary** ([ADR-0012](decisions/0012-solidjs-as-the-application-ui-layer.md)): the application UI runs on SolidJS, and the same single-owner rule draws the line inside the frontend. Solid creates an **empty** host element and the terminal adapter takes exclusive ownership of its descendants — Solid never renders children beneath it, never keys or remounts it during ordinary tab activation, and never expresses terminal render state as reactive state. State crosses that boundary only through explicit imperative methods (`setVisible`, `resize`, `focus`), plus `setTarget`, which hands the host element to the adapter **before** mount so visibility is meaningful from the first activation. ADR-0005's WebKitGTK refresh pump stays inside the terminal controller; framework effects must not drive terminal refreshes.
    - **Visibility is applied before anything measures geometry**, and that ordering is asserted, not assumed. Learned in `nocx-njrx.2`: an adapter that only learned its host inside `mount()` left the pane hidden through mount and the first `viewportChanged`, a hidden pane measures ~0 width in WebKit and non-zero in Chromium, and the settings surface silently rendered its narrow layout with no content column. 544 unit tests and every Chromium e2e spec were green. The repo already carried the same hazard from the other side (`tabs.test.ts`, "hidden tab is not sent a misleading zero rectangle") — an end-state assertion is not an ordering assertion.

  - **The backend owns the emulator, and the RULE above no longer holds** (amended 2026-09-12, [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md), nocx-g5p8c, design §4). Read this bullet before any of the ones above it: the two carve-outs preceding it were exceptions to "the backend does not sniff the byte stream", and that sentence is now superseded. One VT emulator exists per session, in a long-lived runtime beside the PTY, and what it derives IS the user's terminal rather than a private second reading. The refusal list forbidding grid-derived content from being displayed or persisted goes with it. Single ownership is not weakened — it MOVES: the runtime owns the screen, the terminal's modes, the answers to the program's own questions, the committed geometry and the order input is admitted in; the renderer owns layout, painting, selection, accessibility and IME, and what a person does arrives as intent rather than as bytes. xterm.js is removed, not demoted (ADR-0001, superseded).
  - **Marker observations are typed effects, not renderer parsing** (amended 2026-10-07, [ADR-0081](decisions/0081-recovery-and-prompt-boundaries-are-backend-owned-non-authoritative-effects.md)). The emulator recognizes the recovery marker and OSC 133 B in byte order and publishes `recovery` and `promptBoundary` through `session.effect`; it sends no marker bytes or recovery nonce. Both are non-authoritative observations. The recovery episode ID and durable sighting state remain separate from the private shell nonce.
  - **The scrollback moved with the screen** (amended 2026-10-01, [ADR-0078](decisions/0078-the-terminals-history-has-two-tiers-and-the-live-one-is-the-emulators-own.md), `nocx-zg3k3.10`). The rule's "the renderer owns scrollback" and ADR-0009's amendment above predate the backend emulator. History has two tiers: the **live** one is the emulator's own scrollback in the runtime, read by position and paged to the renderer, which holds no history of its own and paints what it is given; the **durable** one is the interval record (ADR-0072), from which cards are projected. After `clear` the live tier shows the emulator's view as it is; only the durable record keeps what `clear` hid.

    **The grid's LIFETIME is superseded too, and it is a separate thing from its powers.** The 2026-08-25 bullet binds when a grid may exist at all — only for an explicitly enrolled pane, discarded at withdrawal, and "an unenrolled pane has no backend grid at any point". An emulator per session contradicts all three sentences, so all three go. Enrolment stops being what CREATES terminal state and becomes an observation authority over a runtime that already exists (`internal/app/paneenrol.go:102` creates the grid and refuses an existing one today; that inverts).

    **What stands verbatim is the list of what a grid may not DECIDE**: no wave state, no lifecycle attempt, no execution attempt, no network destination. Those are POWERS and they are not consequences of where the parser runs. It is written out again here because "a grid may now exist everywhere" reads as "a grid may now decide more" unless it is refused out loud. It decides no more than it did. ADR-0064's second case stands; its re-read-before-the-write mechanism is superseded below, by ADR-0067's commit-point validation. The bootstrap-window carve-out above is untouched either way: parsing VT is not permission to interpret bootstrap readiness tokens or to write bootstrap frames outside their interval.

    **A third power: telling a coordinator what its worker's pane shows** (amended 2026-09-17, [ADR-0070](decisions/0070-a-worker-says-nocx-sees-the-coordinator-judges.md), `nocx-luqz9`). The classification of a worker's pane — idle, blocked — may be delivered to the mailbox of the coordinator holding that worker, as an observation carrying no screen content. It moves no record state: a worker's record is moved by spawn, process exit and close only, and nocx records no outcome at all. The refusal list above stands.

  - **The first power is conditional input under a helper-minted, one-shot target, not a closed key set** (amended 2026-09-14, `nocx-6q1uh.12`, [ADR-0067](decisions/0067-a-write-into-a-descendants-pane-is-one-step-under-a-helper-minted-target.md)). The powers are still **two**. Power (1) is restated again: nocx writes into a descendant's pane one state-changing step at a time — one key, one text atom written as a paste, or one menu option named by its own text — under a **target** the helper mints from the exact snapshot the caller classified, carrying a structural digest of that snapshot's rows, cursor and geometry, and consumed exactly once at the write. The keys a positively identified menu accepts are no longer closed by enumerating what it offers: a target that does not match the frame at the write is refused (`incomparable`) regardless of which key was sent, which is a narrower guarantee than the closed list it replaces, not a looser one. **The re-read immediately before the write moves from the caller to the session I/O owner's commit point** — the party that now holds the frame and the PTY together, since ADR-0066 put the one emulator in the helper rather than beside the coordinator's own agent-typing path — which validates the token there instead of the caller re-reading a microsecond before sending. This power now reaches every pane a caller's descendant chain resolves to through its delegations, not only a directly held participant (ADR-0067, extending ADR-0064 §2); a pane that is not a descendant, including a plain shell, is refused `not_reachable`, never answered. What is still refused stands exactly as above: no wave state, lifecycle attempt or execution attempt moves this way, nocx never chooses an option itself, and a pane's own agent may not answer its own menu.

**AD-7 — Session model: one active PTY or SSH channel per pane.**

- Binds: concurrency and session bookkeeping.
- Prevents: shared-goroutine coupling across tabs.
- Rule: each pane has one active PTY or SSH channel. The backend session registry keys each session by its authoritative `sessionId` and tracks its incarnation. Each session keeps its own goroutine and runtime while active or parked.
  - **Stage 6 open-order race.** The helper and plain SSH channels can coexist briefly while the open order settles. The candidate becomes addressable by the renderer only if it wins and the open commits.
  - **Stage 8 typed SSH.** A committed hosted SSH open can park the local shell beneath it. Only the active incarnation receives pane input intents and resize requests or paints the live grid. The parked shell keeps its helper attachment and last geometry, and its output continues into its own runtime. An authoritative exit of the active remote shell can reveal the parked local session with a fresh snapshot and its geometry. Closing the tab prevents restoration and tears down each remaining session and its workers from top to bottom.
  - The intercepted SSH line enters the local shell history only through an explicit write. The local shell's `$?` retains its local value when the remote shell exits.
  - **Session-id authority is server-authoritative.** The client sends `open{correlationId, ...}`; for a helper-hosted session, the execution host's helper mints the id and the server adopts and returns that same authoritative `sessionId`; otherwise the server assigns it. The client MUST NOT send PTY frames for a session before its ack.
  - **Channel/connection ownership**: `session` owns the channel and references (does not own) a pooled `ssh` connection from AD-4. The shared `Channel` interface declares `Resize() error` (may return an unsupported error) and a `Disconnected` signal, so local-PTY and SSH both feed AD-9 reconnect uniformly.
  - **Control ordering is per authoritative session, not per connection or server.** Intent, resize, close and detach share a FIFO for each session across sockets; unrelated sessions run independently. The server admits at most 32 running-plus-queued session operations in total. Idle session queues and workers are reclaimed; transport shutdown fences admission and cancels/drains the admitted work under its existing bounded policy.
  - **An operation is declared before it can run, and busy is not an answer** ([ADR-8eej3e66](decisions/8eej3e66-every-operation-is-catalogued-with-its-lifetime-and-busy-is-not-an-answer.md), nocx-3an1s.1.1). Every operation has one declaration in `internal/operation/catalog` with a finite lifetime; the wire contract is generated from it. Whole-domain gates give way to order per resource and bulkheads per failure domain, in stages, and until the last stage the gates and refusals described elsewhere in this document still exist.
  - **Closing retires the identity before waiting on the process.** The session-domain gate protects atomic removal from the registry, not the helper's teardown round trip. Once retired, an ID cannot be reattached; its captured session completes teardown and profile accounting even if the requester cancels. A slow close therefore cannot hold the session gate against another tab's resize, close or detach. Admission refusal before retirement leaves the session live.

**AD-8 — Interface-first + dependency injection paradigm.**

- Binds: every module boundary.
- Prevents: concrete-to-concrete coupling that blocks swapping and testing.
- Rule: every module lives behind an interface and obeys SRP; wiring happens via **manual constructor injection at a single composition root** — the default. `google/wire` was archived read-only (2025-08-25); treat any compile-time DI tool as an optional codegen convenience only [ASSUMPTION]. This same seam is the future plugin seam — a plugin is just another implementation registered at the composition root.
  - **Variation is expressed by the interface, never by a fork inside an implementation.** No mode strings, flag parameters or type tests selecting between behaviours: if behaviour differs, that difference is a method the implementation overrides or a policy the caller supplies. The test is whether a new implementation can be added without editing a `switch` and without copying lines — the same property that makes this seam a plugin seam. Corollary of AD-6: one behaviour copied into every implementation has as many owners as there are copies, and the next implementation is the one that forgets it.

**AD-9 — Reconnect / replay ownership.**

- Binds: session + transport + ipc + terminal.
- Prevents: data loss or corrupt render on a dropped WS; scrollback dual-ownership.
- Rule: the backend holds a **bounded per-session output ring** keyed by a monotonic byte-offset; the frontend acks the last-received offset, and only the connection currently registered as that session's subscriber may advance the ring. On reconnect the frontend sends its last offset and the backend replays from there, or emits an explicit `reset` (clear + resync) if the offset is past the buffer.
  - This replay ring is **transport buffering, not scrollback ownership** — scrollback stays frontend-owned, so AD-6 is intact. _Its last clause was made false by ADR-0066 and is restated by [ADR-0078](decisions/0078-the-terminals-history-has-two-tiers-and-the-live-one-is-the-emulators-own.md): scrollback is the runtime emulator's (AD-6)._
- **Amendment (2026-09-12, [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md), nocx-g5p8c): replay is not how a client reaches the same screen.** The rule above recovers a client by handing it bytes it must EXECUTE, which is why it needed a reset when the offset fell past the buffer — and a reset is a cleared screen. With the emulator on the backend, an attaching or reconnecting client receives **a snapshot revision** — the cards through revision R and the live frame at R — and then the changes after R. Geometry, the active presentation, the running block and the availability of an artifact all belong to that same revision, because a card sealed between two independent reads is otherwise in neither of them. The `session.output` contract and its no-grid reasoning are superseded with the rule. **What the ring is still for**: transport buffering and AD-10's one lossy case on a helper-owned host, unchanged.

**AD-10 — Backpressure / flow-control.**

- Binds: transport + session + ipc + terminal.
- Prevents: OOM, dropped bytes, and cross-tab head-of-line stalls on the shared WS.
- Rule: bounded in-flight-byte **credit per session**; when the credit is exhausted, apply backpressure to the PTY/SSH read (throttle the source — **never drop, never grow unbounded**). Bytes are lossless and ordered; per-session fairness ensures one busy tab cannot starve others.
- **A local read turn is bounded, but a freshness barrier is not approximated.** The helper owner reads and ingests at most one 32-KiB chunk per quantum, then considers input, expiry, revocation and lifecycle work. Unconditional interactive input can proceed between chunks; checked, token-bearing or preconditioned input waits for an actual EAGAIN or an ended read side before validating the screen. Positive reads, short reads and EINTR are not barriers. Ordinary outstanding input is bounded at 64 across ingress, pending and in-flight work; priority access bumps retain admission through the bounded ingress channel. Refilling ingress delays pending writes without starving output, completions or expiry.
- **Amendment (nocx-k6p18.3): exactly one lossy case, and only on a host the helper owns.** A helper-hosted session's output window is **bounded**; when it is full the **oldest bytes are discarded** rather than the source throttled, and a reader asking for a discarded offset is told the window's base instead, with the range it lost stated explicitly. Every other path stays lossless and ordered — the coordinator's own replay ring (AD-9) is unchanged and still throttles.
  - Why the exception exists: on a host the coordinator can be replaced by an update, a crash or a quit, and throttling then means a three-hour build **stops because nobody is watching**. Losing the oldest bytes of a stream nobody is reading is the cheaper failure, and it is what makes the promise implementable without a disk on the host.
  - The loss is **stated in the product**, never only logged: a reader whose cursor falls behind — at attach or mid-stream — receives an explicit reset carrying the gap, and the recording records the hole rather than stopping at it.
  - The bound is per session, travels at spawn, and the session keeps it for its whole life; the helper clamps it to a floor strictly above the credit limit, a ceiling, and a helper-wide aggregate budget, because the memory is spent on somebody else's machine.
  - **A reservation whose answer reached nobody is released by the helper that made it** (amended 2026-11-09, [ADR-4snvrwxd](decisions/4snvrwxd-ownership-is-the-set-of-answers-and-a-frame-that-failed-reached-nobody.md), nocx-ouru5.1.5). A spawn reserves its window, its row buffer and its lifecycle window before its answer exists, and that answer carries the session's only name. When the caller withdraws before the frame is written — a cancelled open, a tab closed while it is still connecting, a transport that died — the helper ends the session it has just made, because no other party ever could: the sweep closes only EXITED sessions and an interactive shell at a prompt never exits. The withdrawal is decided where the answer is written rather than inside the handler, and an answer counts as delivery only if its frame reached the wire: ownership is decided over the whole set of answers that name the session, and a session is ended only when the last of them reached nobody — while the key it was claimed under stays closed until the shell it named is gone.
- **Amendment (2026-09-26, [ADR-0075](decisions/0075-an-overflowing-row-stream-ends-the-block-in-flight-incomplete.md), nocx-2v80t.3.40): the block row stream does not record through its hole.** The sentence above, "the recording records the hole rather than stopping at it", still binds the helper's output window, but no longer the stream of rows into block history. When either side's row buffer overflows, the block in flight ends **incomplete** and recording resumes at the next command's end marker, so an end is never attributed to a block it does not name. Both buffers are the person's settings (`history.helperBufferMB`, `history.coordinatorBufferMB`). The helper clamps its buffer to a floor, a ceiling and the same helper-wide aggregate budget as the window; the coordinator's bound counts every queue that holds rows or closing screens.
- **Amendment (2026-09-12, [ADR-0066](decisions/0066-one-emulator-and-it-is-the-backends.md), nocx-g5p8c): frames are not bytes, so "lossless and ordered" no longer describes the whole promise.** Three classes, and every payload belongs to exactly one. **Lossless and ordered** still binds what must never be lost: the ingest into the emulator, and the ledger. **Coalescable** is what frames are — intermediate visual states nobody was shown are explicitly lossy, because that is what frame-rate coalescing IS, and calling it lossless would be a promise the design cannot keep. **At-most-once with a duplicate policy** is for effects that change no cell: a bell, a notification request, a clipboard write, a title. A full frame must never repeat one. Bounded per-session credit and per-session fairness still bind, expressed over frames rather than over bytes. **This invariant is therefore superseded in its shape before its replacement is written, and that is stated here rather than left to be discovered** — `nocx-ygxjv.4` owes the contract, in `contracts/` where it crosses the wire.
- **Amendment (2026-09-12, nocx-ygxjv.4) — the replacement exists, and it is `internal/sessionruntime`'s.** The three classes are declared there as vocabulary: `DeliveryClass` (`DeliveryLossless`, `DeliveryCoalescable`, `DeliveryAtMostOnce`), `EffectKind` and `Effect`, the latter carrying the `EffectID` that makes a duplicate recognisable — two deliveries of one identity are one bell — and the bounds as NUMBERS rather than adjectives: `MaxIngestBytes` (one ingest call; a larger one is REFUSED rather than truncated), `MaxPendingSequence` (the bytes of an unterminated escape sequence the runtime will hold; the excess is dropped and the loss is stated, never a silent trim) and `MaxPendingFrames` (one session's consumer queue; the excess is coalesced and reported, and the allowance is per session and never transferable). Two of the three classes are now asserted by schedules, each paired with the removal of the one rule it rests on: a consumer that NEVER READS cannot grow the runtime past `MaxPendingFrames`, cannot cost the lossless ingest a byte, cannot spend another session's allowance, and is TOLD what it lost; a hostile capture costs work linear in the bytes the runtime examined and never in a count inside them, and an unterminated OSC or a DCS larger than any bound is bounded or refused. **Which bound is the EMULATOR's is named in the contract rather than implied** — `REP`'s clamp (libghostty-vt's 65535 against x/vt's projected ~180 s and ~10⁹ allocations, ADR-0065) and a real parser's own limits are `nocx-ygxjv.2`'s, and no schedule there measures an emulator that does not exist yet. **No `contracts/` schema accompanies it, deliberately**: these classes are the runtime's own vocabulary, and the shape they cross the wire in IS the frame format, which is epic `nocx-zg3k3`'s. A schema written now would describe a shape nothing sends, which is the failure `…_OverTheWireConformsToContract` exists to catch, so the wire half follows the frame format rather than preceding it.

## Cross-Cutting Concerns

**DI / replaceability.** Modules depend only on abstractions; the composition root is the one place concrete implementations are chosen and wired. Swapping SSH backends, transports, or loggers is a one-line change at the root, and every module is independently testable via injected fakes.

**Shutdown ownership.** The composition root closes the encrypted content store
after transport shutdown has joined every admitted session-output recorder,
including recorders whose ring was removed from the live map. Other background
owners retain their existing stop/cancel paths; this is not a universal join
guarantee. Closing the store drains its writer and releases the SQLite connection,
rather than delegating that ownership to process exit. App test fixtures own the
same teardown, including roots that were constructed but never started.
The recorder join is deliberately unbounded, unlike the control-plane drain:
a recorder is a commit interval, and abandoning it would lose output the
session already produced. The accepted cost is that a store write that never
returns holds shutdown open with it; the cure for that is in the store, not a
timeout here.

**Quality gates & CI.** Enforced from commit #1: both Go and TypeScript are gated the same way — format, lint, and test. Go uses `golangci-lint` and `gofumpt`; the frontend is held to the same bar. The per-commit gate is the `.githooks/pre-commit` hook, and since `nocx-hzsiv` it is a **static** gate — format, lint, types, ratchets, contracts, no test runner and no container. The tests are `make ci`'s and CI's; GitHub Actions (`ci.yml`) runs on every pull request to `main` and on manual dispatch, and is _called_ by `release.yml` on a version tag so a release gates on a green suite. The `pull_request` trigger is the mechanical enforcement of **no merge without green** on `main` (nocx-q36): the pre-commit hook and `make ci` give the identical checks as fast local feedback, but a hook is bypassable with `--no-verify` and `make hooks` is a per-clone step a fresh checkout may skip, so for anything arriving through a pull request CI is the gate that cannot be side-stepped. Be precise about the shape of that claim: there is deliberately **no `push: [main]` trigger**, so a direct push to `main` is ungated. Work reaches `main` through a pull request as a rule, and the owner keeps the exception for themselves — the trigger list is that policy written down, not an oversight to be closed. What protects a _release_ is separate and unconditional: `release.yml` calls `ci.yml` on the tagged commit, so the suite is green on the exact commit being shipped however it got to `main`. `ci.yml` no longer has its own tag trigger — with `release.yml` calling it, keeping one would run the whole suite twice per release. Tests are mandatory (TDD) for every language.

**Logging / observability.** Structured logging via Go `log/slog`, context-propagated, behind a swappable logging interface. Metrics and tracing seams are designed-for but not built (YAGNI). The frontend logs to the browser console and those logs are forwardable to the backend.

The helper daemon shares the bounded log writer and sends crash output to a
separate receiver that survives log rotation by another generation
([ADR-z48fqnay](decisions/z48fqnay-the-helper-keeps-crash-reports-across-log-rotation.md)).
On shutdown, the daemon gives the receiver one second to exit on EOF. If it
sends a kill, it waits up to one more second for the child to be reaped and its
final diagnostic to be written before closing the log.

**Testing strategy.** TDD from the start; unit tests per module against interfaces with injected fakes; integration tests across the transport boundary (WS protocol contract, including AD-9 replay and AD-10 backpressure) and the session/PTY path. The frontend is a peer test surface: the `ipc` wire-protocol contract against Go framing (`internal/transport/frame.go`), the session lifecycle (`connect` → `open` → authoritative `sessionId`, AD-7), and renderer-facing behaviour. `tsc --noEmit` is the frontend's **static analysis** — not a test (a promise that never resolves type-checks perfectly). The per-commit gate is the pre-commit hook, which since `nocx-hzsiv` checks statically and runs no suite; the suites belong to `make ci` and to GitHub Actions, which runs on pull requests to `main` and — via `release.yml` → `ci.yml` — version tags.

**Governing principle.** Keep the architecture clean: no accumulated tech debt, no backward-compatibility constraints (greenfield — break and refactor freely), no dead code (delete aggressively), no quick-win hacks. YAGNI still applies — do not build speculative features.

## Operational / Environmental Envelope

- **Build & CI.** GitHub Actions lints, formats, and tests every change. Building happens once, in the nightly producer `release-build.yml`: it compiles both platforms in parallel — `build-macos` (universal bundle) and `build-linux` (AppImage) — and publishes a dated nightly carrying a `.dmg` (human install on macOS), a `.zip` (the macOS updater payload), an `.AppImage` (Linux install _and_ updater payload), and an ed25519-signed `manifest.json`. `.github/workflows/release.yml` (**Release**) promotes a tried signed nightly without rebuilding: it has no tag trigger and calls no CI job of its own ([docs/releases/promotion.md](releases/promotion.md), ADR-0097). No app store and no publisher signature; the reasoning is in ADR-0003. The single Go codebase cross-compiles to multiple targets: desktop backend, web server, and (Phase 2) the remote helper.
- **A release is a tag, never a branch.** A stable version is not chosen by hand: promotion derives it from the authenticated nightly it publishes, and its `vMAJOR.MINOR.PATCH` tag is the whole record ([docs/releases/promotion.md](releases/promotion.md)). The version reaches the binary through `-ldflags` (`internal/version`) and the macOS plist through a build-time `wails.json` patch. There is no `VERSION` file and no bump script — a nightly embeds the open milestone's line with the next patch after the highest stable tag on it ([ADR-4wzkra75](decisions/4wzkra75-a-nightlys-version-comes-from-the-open-milestone.md), superseding ADR-79b6cy61's version source), and the nightly's own tag comes from `release-build.yml`'s `validate`, which derives it from the build instant it stamps. A stable tag must point at a commit reachable from `main`; `validate` refuses anything else. The `version` fields in `package.json` and `frontend/package.json` are npm metadata, are read by nothing, and are not the product version.
- **Signing is verified before it is trusted.** `sign` generates the manifest, signs it with `RELEASE_SIGNING_KEY`, and then checks that signature against the keyring compiled into the very build being released (`internal/update/keyring.go`) — because a signature only ever verified by the key that made it proves nothing. That job runs on a dry run too, so the key and the shipped keyring are proven to be a pair before a tag exists. Only `publish` is gated on the tag, and it is the only job holding `contents: write`.
- **macOS packaging.** Wails v3 packages the desktop app (`.app` bundle) with the Go backend embedded and the frontend bundle served into WKWebView. macOS and Linux ship now — Linux as an AppImage (linuxdeploy + GTK plugin) bundling the GTK/WebKitGTK stack into one self-replaceable file (ADR-0007); Windows is Phase 3.
- **Config / data locations.** Plain files in the OS config dir — `~/Library/Application Support/nocx` on macOS. Settings/themes/keybindings as JSON or TOML [ASSUMPTION: exact format TBD]; tab-restore as a small session file. The Phase-2 vault is a separate encrypted, single-machine store with no sync.
- **Development and release own separate profiles.** The directory name is chosen by the build, not by a caller: `-tags release` resolves `nocx`, and every other build resolves `nocx-dev` (`internal/storage/appdir.go`). So `wails dev`, `make dev-web` and the Playwright suite — which launches a backend of its own — cannot read or overwrite the documents an installed nocx owns. The tag is on the release side deliberately: forgetting it costs a developer an empty profile, never a user their data. This replaces nothing else; it is the safe default underneath the per-run state directory that parallel e2e workers will additionally need (nocx-ti8w).
- **Tab-restore ownership.** The restore record is assembled at persist time from backend-owned `{sessionId, kind, host}` plus a frontend-supplied `cwd` snapshot; `config` persists, the frontend supplies — one writer, defined inputs.
- **Web target deploy (later).** The same Go core runs as a network service serving the frontend bundle + WS. Security invariant: auth token + bind-to-localhost by default; exposure beyond localhost is an explicit, deliberate configuration.

The local helper's Darwin spawn disclaims inherited macOS responsibility so
its own signed, content-addressed binary remains the responsible code while
an app update replaces the coordinator. The helper carries its own embedded
Local Network usage description; Linux spawn is unchanged
([ADR-qy0pf1va](decisions/qy0pf1va-the-darwin-helper-owns-its-responsible-code-from-spawn.md)).
The window warns before an incompatible helper update. At startup, the
coordinator asks the verified older helper to close only the saved local
sessions of the affected profile. Only a confirmed close is attributed to
the update ([ADR-af7e2k9m](decisions/af7e2k9m-retire-incompatible-local-helper-sessions.md)).

## Deferred / Seams (Phase 2+)

- **Web version** — same core served over the network. Revisit when a non-macOS or remote-access need appears (Phase 2/3).
- **Secrets vault** — separate encrypted single-machine store, credentials injected through the SSH interface. Revisit at Phase 2 start.
- **The remote helper, and it is no longer a seam to revisit** — a cross-compiled Go binary that SPAWNS THE SHELL AND OWNS ITS PTY on the host, and answers git, filesystem, environment and completion natively. It is the EXECUTION HOST, not a metadata feed: it replaces the script substrate for hosts that install it by consent, while Tier A remains the substrate everywhere else, so AD-5's purpose — no MVP feature coupled to a remote install — is preserved. Because it holds the PTY, a session outlives the ssh channel and survives a nocx update; that is what turns this from an optional enrichment into the thing levels above it stand on. Planned and ordered rather than deferred: `br list --label remote-host`. **Not** what Warp calls warpify: warpify is Tier A shell hooks, which is `nocx-pu4` and is being built now. This entry used to carry that name, which invited a reader to defer the wrong thing.
- **Splits / panes** — in-window layout above the session model. Revisit at Phase 2.
- **Scrollback search (find-in-output)** — frontend-owned over existing render state. Revisit at Phase 2.
- **Plugin API** — no runtime built now; the interface-first + DI + composition-root design already is the seam. Revisit only if third-party extension becomes a goal.

## Risks / Open Questions

- The VT-frontend OSC / API risk was resolved in
  [ADR-0001](docs/decisions/0001-xterm-js-as-vt-frontend.md).
- ~~**Wails v2 vs v3.**~~ **Closed.** The open question was whether a Phase-2 feature would force an earlier v3 migration; multi-window did, and the shell moved in `8004fd72` (`nocx-mgbjx`). See AD-3.
- **Config format** — JSON vs TOML for settings/themes/keybindings is unresolved. [ASSUMPTION: either; leaning JSON/TOML per module.]

### Assumptions to confirm

- [ASSUMPTION] `google/wire` was archived read-only (2025-08-25); manual constructor injection at the composition root is the default, and any compile-time DI tool is an optional convenience only.
- [ASSUMPTION] Persisted config format (JSON or TOML) not yet fixed.
- [ASSUMPTION] Frontend log forwarding to the backend is desired but its transport/verbosity is unspecified.
