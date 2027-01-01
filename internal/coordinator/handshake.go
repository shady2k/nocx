// Package coordinator serves the nocx daemon's discovery socket: the
// newline-delimited JSON channel over which a launcher learns which daemon
// is running and how to reach its WebSocket.
//
// The split between this socket and the loopback TCP the WS server already
// listens on is forced, not stylistic (design §4). A WebView cannot speak a
// unix socket, so the renderer must have TCP; TCP has no peer credentials,
// which a unix socket does. So the socket is where trust is established and
// TCP is where the bytes flow, and the only thing that crosses from one to
// the other is the token the transport minted for this launch.
//
// The token is why the peer checks here are not defence in depth but the
// barrier itself: anything that reads this socket can attach to the
// backend. It therefore never reaches disk, argv, the environment or a log
// line — see [Server.serve], which is the only code that ever names it.
package coordinator

import "context"

// ProtocolVersion is the version of the whole window<->coordinator surface:
// this socket's request/response shapes AND the loopback WS control plane the
// token it hands out opens, every frame under contracts/ included, plus the
// embedded shell integration and lifecycle wire (ADR-0104).
// It is deliberately separate from the build version: two builds of the same
// release may speak it, and one build may not speak another's.
//
// A launcher compares its own constant with the daemon's and decides what to
// do about a mismatch. That comparison is not here — this package makes the
// fact available and states nothing about what a client should conclude from
// it. What keeps this constant honest is the fingerprint committed beside it:
// testdata/protocol-surface-v<N>.golden covers contracts, discovery shapes,
// embedded shell integration and lifecycle wire sources. A surface change
// fails until this number moves and a new golden is written (ADR-0104, and
// protocol_surface_internal_test.go for the mechanism).
//
// 15 (nocx-3an1s.2.4): git's per-checkout order and per-mount bulkhead
// reached the control plane, and the declaration table's measured turns with
// them.
//
// 17 (this integration): the operations surface gained what a waiting call
// and a stopped one need — a cancelled mutation's one of three answers
// (operation.outcome and the mutation-replayed refusal), the
// credit window the renderer queues calls under (transport.credit,
// ADR-8eej3e66 §7), and the filesystem's per-binding order and failure
// domains. A window that shows a waiting call or asks what became of one
// therefore speaks to a coordinator that can answer, and one pairing the
// other way is refused at the handshake instead of at the method.
//
// 18 (nocx-3an1s.2.7, over main's 17): the capacity refusal left the wire.
// The -32004 answer and the control.saturated notification are gone
// (ADR-8eej3e66 §8, stage 8), the lane with them, and a call whose declared
// lifetime ran out before it started answers -32005 with the catalogue's own
// reason (contracts/operation.expired.schema.json). A window built against 17
// handled a refusal class that no longer exists and would meet the expiry
// answer as an unknown code, so the two versions do not pair. The golden was
// written over the MERGED tree: this branch's first golden was computed
// before origin/main's own surface changes arrived, and the digest moved with
// them.
//
// 19 (this branch, over main's 18): the settings declarations crossed the wire
// with their translation keys — `settings.describe` gained `sectionKey` and
// `zeroLabelKey` — which is a surface change and therefore a bump.
//
// 20 (fix/nocx-ouru5-tabs, over main's 19): two surface changes in one branch,
// both from beads about the tab strip. `open.params` gained `cwd` — the
// directory a LOCAL pane's program starts in, which the tab menu's Duplicate
// sends and the validator refuses on an ssh open (nocx-ouru5.1.1's Duplicate
// sibling, nocx-ouru5.1.4) — and the embedded zsh integration moved: its
// end-of-run fence is now written from its own precmd hook, forced to the
// front of precmd_functions (nocx-ouru5.1.1). Either alone moves this
// fingerprint, because contracts and the embedded scripts are both part of the
// surface ADR-0104 declares.
//
// 21 (fix/nocx-evj4b.1.5-mac-sshd, over main's 20): the embedded shell
// integration moved again, in both script tiers. Their background snapshot job
// now gives the terminal up before it runs — `</dev/null` plus a subshell-level
// stderr in scripts/nocx.bash, `</dev/null >/dev/null 2>&1` in
// scripts/nocx.zsh — because a job that inherits the pty keeps the SESSION
// alive after its shell has exited: sshd ends a pty session by draining that
// pty, so `exit` returned the shell and not the session on macOS, and a closed
// window left a session behind (nocx-evj4b.1.5). No frame changed; the scripts
// are part of the surface ADR-0104 declares, and a published byte of them
// moving is a bump.
//
// 24 (fix/nocx-evj4b.1-2-submit-framing, over main's 23): session.intent's
// params gained `framing`. "auto" (or absent) frames a paste by the program's
// own mode 2004; "bare" never brackets it, for the composer's submit behind a
// live integration, where the editor holds the whole line and a mode belief the
// ssh path cannot prove must not decide the encoding (nocx-evj4b.1.2). A window
// that asks for a bare paste and meets a coordinator built before this field
// would be answered "invalid session.intent params: unknown field framing",
// because session.intent's validator is a closed set (internal/transport/
// ws_intent.go); the two versions do not pair.
//
// 25 (fix/nocx-4y82c-1-11-echo-twice, over main's 24): the stored block rows
// summary carries WHERE A BLOCK'S OUTPUT BEGINS. The `summary` definition of
// contracts/ledger.blockRows.schema.json declares `outputStartRow`
// (nocx-4y82c.1.11) — an optional integer beside the dropped and lost counts,
// so a reader can drop the command's echo — and a declared field is a surface
// change even when it is optional and its absence means "no mark". Both
// changes are in this tree: the branch's own 24 was written against a main at
// 23, while main took 24 for the intent framing, so the merged surface is one
// above main's and the golden below is written over the MERGED tree.
//
// 26 (fix/nocx-ouru5-1-18-panel-per-tab-2, over main's 25): the panel belongs
// to the tab. `tabs.setPanel` is a new method, the tab shape gained
// `panelView` and `panelCollapsed` (carried on every tabs.* result and on
// layout.read), and the UI-state document's `sidebar` lost `collapsed` and
// `activeViewId` — the window-wide pair it kept until this version. A window
// built against 25 would read a tab's panel as absent and would send a
// document refuses, so the two versions do not pair.
//
// The number in a stage branch means only that ITS surface moved; this is the
// number the integrated surface carries, and its golden is the one written by
// the recipe over all four stages at once.
// 29 (diag/nocx-peg8e-1-1-top-split, over main's 28): block.outputStart's
// description declared the anchor as a fixed place — "the anchor's screen row"
// — and it is now the running interval's CURRENT screen cut, refreshed when a
// program repaints rows above its own start (ADR-23dn5775, nocx-peg8e.1.1).
// No field was added or removed: `row` moves and `fromRow` stays the
// interval's one start, which is exactly the reading a window built against 28
// cannot make, because it clips the live region at the first anchor it saw and
// loses everything a primary-screen program painted above it. A contract's
// text is part of the surface ADR-0104 declares, so this is a bump.
//
// 30 (nocx-a62cl.3.5): skills.* contracts are removed, agent approval
// shapes change, and exact approval retirement is published. A window using
// the previous surface must not pair with this coordinator.
//
// 31 (nocx-a62cl.12.1): agentRecords.detect is added, so a window built
// against 30 does not know the method Settings now calls.
//
// 32 (nocx-a62cl.14.4): agentRecords.catalogue is added, so a window built
// against 31 does not know the method Settings now calls for an agent's models.
// 33: roles select a model per agent; conversations keep their first model.
// 34: agent.status reports harness readiness instead of endpoint health.
// 35 (nocx-a62cl.5.6): endpoints and agent.dump leave the control plane.
// 36 (nocx-a62cl.13.1): agent.runState carries the agent's stated token usage.
// 37 (nocx-oalo1.5.5): the merged SSH foundation adds pane.connection,
// pane.reconnect and pane.opened, and retires session.liveness.
// 38 (nocx-a62cl.6): agent.steer sends a message into the turn a window is
// watching and says what became of it (steered, or kept for the next
// question), and agent.cancel and agent.runState carry droppedSteers, the
// messages a cancelled turn's agent never used, so a window built against 37
// could neither steer nor ask a dropped message next.
// 39 (nocx-oalo1.11.2): the integration method is the HOST's. The open result
// carries `integrationMode` where it carried `desiredMode`, the open request
// and every profile and group shape lose their copy of it, and
// connections.setIntegrationMethod no longer patches a saved connection — so a
// window built against 38 would send a field this coordinator refuses
// (additionalProperties: false) and read one it no longer sends. Two new
// methods, connections.hostMode and connections.setHostMode, are how the
// connection editor reads and writes the host record now; a 38 window does not
// know them, which is the second half of the same incompatibility.
// 40 (nocx-oalo1.11.1, ALX-53; nocx-oalo1.11.2, ALX-72): the connection
// editor's five states are on the wire, and the connect-time answer with them,
// over one version carrying both. An applied integration-method answer is
// always a result, with required hostRecordSaved stating its durability — an
// error never means that the answer was applied. The host-mode read gains
// `hostKnown`, without which a 39 window cannot tell "nobody answered" from
// "never connected" and would show a method it could not write; the write
// loses `note`, because a record that could not be persisted is now an error
// carrying the reason the field shows, and nothing about the host changes. The
// connect-time ask carries `profileId`, which is where a 39 window's copy would
// claim a typed ssh can be changed "from the connection's settings" it does not
// have.
// 41 (nocx-oalo1.11.11): connections.setIntegrationMethod gains required
// helperConsentSaved in its result; a version 40 window does not read it.
// The integration axis also names host-key-unconfirmed when delivery cannot
// be authorised without an authenticated host key.
// 42 (nocx-pd55v): the embedded shell integration's agent wrapper changed, and
// the scripts this build hands to a pane are part of this surface (ADR-0104).
// An interrupt recorded while a launch's resolution was read now cancels the
// launch before it enrols, instead of spending the launch ticket on an agent
// the last door refuses to run, and the branch that cancels an admitted
// enrolment withdraws the interval that enrolment opened rather than leaving it
// live until the session's output ends. A 41 coordinator would keep serving a
// wrapper whose cancel leaves that interval open, so the number moves and the
// launcher replaces it. The wire the helper speaks is untouched: what moved is
// what the shells do with a cancel.
//
// 43 (nocx-oalo1.6.2; nocx-pd55v, over main's 42): the far helper's axis reaches
// the window. pane.connection carries it as a REQUIRED
// helper{state, reason, action}, and connection.helperRefresh is the one action
// on it — it redials a helper already installed and never installs, and it is
// answered only for the frame whose helper offered that action, at that frame's
// epoch. A window built against 42 neither reads the member nor knows the
// method, so it must not pair with this coordinator. The branch was written
// against 41 and took 42 for itself; main took 42 first for the embedded
// integration's wrapper (ADR-0104), so this is the MERGED surface one above it
// and the golden below is written over the merged tree.
//
// 44 (nocx-oalo1.13.5): tunnel.open's refusal carries a typed cause. Its error
// payload gains a required `reason` with one value, `address-in-use`, for the
// failure this build can act on — a local bind somebody else already holds —
// and the window answers it by opening the same forward again on a port the OS
// allocates, exactly once. The schema that describes it,
// contracts/tunnel.error.schema.json, is part of the surface (ADR-0104), so a
// 43 window validating the payload against the previous shape refuses one that
// now conforms: the number moves with the contract.
// 45 (nocx-a62cl.11, leaf .11.3): the assistant can list a directory and
// search file contents on the pane's host — `files.list` and `files.search`
// join the declaration table, so their params schemas are part of the surface
// and the approval contracts' `tool` enum grows by those two names. A window
// built against 44 renders an approval for a tool its union cannot name, and
// the enum is what makes that a compile error there rather than a branch that
// is never taken; hence the number moves with the contracts. The stage bumps
// this ONCE and this leaf is where the contracts change: .11.1, .11.2 and
// .11.4 touch no schema.
//
// 46 (nocx-oalo1.13.3): ports methods use the pane ID to reach discovery on
// its connection. The ports error schema carries a typed refusal, and the
// discovery result drops the old connection-loss flag and policy-refused
// state. The window reads forwards from tunnel.list even when discovery is
// unavailable. An older window sends profile IDs and expects forwards in
// the discovery result, so the handshake refuses that combination.
//
// 47 (nocx-oalo1.25): pane.connection shellFailure carries a required sequence
// so the window can recognize a refusal it already answered across repeated
// notifications and retries. Protocol 46 does not carry that identity.
//
// 48 (nocx-oalo1.7.2): pane.opened carries newShell and replayFrom — whether
// the answer is a SECOND shell beside the pane's old one, and where its output
// stream begins — and pane.connection's shellFailure carries `retryable`, which
// tells a wait nobody could answer from a refusal a person must act on. A 47
// window reads a re-attachment as a replacement, resumes its cursor at zero
// over a nonzero stream, and reports a helper nobody could ask as a hard
// failure; all three are wrong statements about one reconnect, so the number
// moves with the contracts.
//
// 49 (nocx-oalo1.7.1): pane.connection's failed branch gains the cause
// `known-hosts-invalid`, this machine's own trust store being unreadable or
// unparseable rather than a verdict about the host. A window built against 48
// has that enum in its validator, so it drops the one observation that would
// tell a person which file to edit and leaves the pane saying it is still
// connecting — a soft degrade the product may not show (AGENTS.md), and a
// contract's text is part of this surface (ADR-0104), so the number moves.
// The helper's own connection-state contract carries the same value and is
// outside this fingerprint deliberately: it is the helper<->coordinator wire,
// versioned by the helper generation the coordinator installs.
//
// 54 (nocx-oalo1.9.2, over main's 53): the pane shape gains `profileId`,
// `sshHost`, `sshPort` and `sshUser` — the saved connection a pane was opened
// from and the route it applies at — and the three param contracts that mint
// a pane accept them (panes.create, tabs.create's firstPane and
// workspaces.create's firstPane). A window built against 53 reads a
// layout.read answer whose pane rows it does not know, drops the four fields,
// and restores every saved connection by matching the endpoint string — which
// is precisely the defect those columns end (nocx-yrgxc). A contract's text is
// part of this surface (ADR-0104), so the number moves.
// Version 55 adds the system SSH reason and explicit reconnect action.
// Version 56 includes stored-route restores, plain SSH exits and ambiguous
// profile matches from the unified resolver review.
// Version 57 adds pane parking and restoration, even when no shell status is
// available, and the typed SSH open plan, refusal and cancellation. Typed SSH
// options use the frame budget.
// Version 58 exposes the helper-upgrade close verdict in sessions.live and
// includes the local helper protocol version in the compatibility surface.
// Version 59 lets sessions.live retry one legacy-helper close and acknowledge
// the cause for the exact session that ended.
// Version 60 aligns the sessions.live params schema with its null handling.
// Version 62 adds agent.newChat and chat activity to agent.status.
// Version 64 requires Tabby import confirmation and exposes coded preview warnings.
// Version 66 carries the coordinator build timestamp on discovery.
// Version 67 adds the files.download save reporting hint for native saves.
// Version 68 carries the local-network refusal for restored SSH tabs.
// Version 69 adds native window drops to discovery.
// Version 70 lets pane.connection's plain transport carry no reason, adds the
// unknown transport (a live shell whose transport this backend cannot confirm)
// and the transport-unverified helper axis.
// Version 71 is ONE transition carrying three contracts of one feature
// (ALX-2838): agent.runRequest's `origin` — the Ask action a command belongs
// to, so the renderer can seat the command's block in that step once the
// authenticated lifecycle proves the start instead of adopting the next block
// that opens; agent.runToolCall as a closed union of `started` and `settled`;
// and `caused[].summary` on ledger.get, so one TOOL step reports its recorded
// outcome, interval and bounded preview from the same record live and
// restored. One bump and not three because no build outside this branch ever
// served 71: the version is a boundary a peer agrees on, not a log of how many
// edits a branch made, and a peer compiled from this branch speaks 71 while an
// older one is refused as incompatible, exactly as any other bump.
// Version 73 adds the readopt-bind failure to pane.connection, so a live
// restored shell has an actionable connection header if recovery expires.
// Version 74 adds withdrawal of an accepted, unsent lifecycle attempt.
// Version 76 makes a forward carry the connection it runs on and makes
// tunnel.list answer only for that connection, so the Ports panel of one SSH
// tab no longer shows — or stops — another tab's forward (nocx-oalo1.21).
// Version 77 (nocx-j5e11) tells an open window that a late replay settled a
// carried-over command (ledger.reconciled), so the block is redrawn with its
// real outcome instead of leaving the restart notice to disappear alone.
// Version 78 (nocx-zs789) carries the right rail's server arrangement on
// uistate idioms — pinned, listed or hidden modules, in draw order — so a pin
// survives a restart instead of being a fact only the running renderer holds.
// Version 79 (nocx-jnf99) carries protected submissions and one-use remote
// sudo prompts. Helper ABI 44 adds reverse request withdrawal and sudo tickets.
// Version 80 (nocx-y5jx1) adds serverpanel.bootstrap: the nonce'd loopback URL
// the window frames the server panel from, with the sandbox tokens the frame
// element must carry. The panel's page is served by that origin, not by the
// control plane.
// Version 81 (ALX-3134) lets a remote sudo card offer a stored sudo password
// for confirmation: the request carries the row's binding and the answer may
// confirm it without carrying any material.
// Version 82 is 81's surface restated after the two sudo-password contracts
// were formatted by prettier in the same unmerged branch: the wire a window
// sends is unchanged, but the bytes this fingerprint reads are, and a golden
// is never refreshed under the version it was already written for.
// Version 83 (nocx-y5jx1) adds the helper's `services` service that fills the
// panel (ABI 45, and 46 answers with the command's own unparsed text), and
// binds serverpanel.bootstrap to the session and module it frames rather than
// to a pane id.
// Version 84 (ALX-3237) makes a rail item's `visible` literally required and
// a boolean. `uistate.set` decoded a missing or `null` member as `false` and
// stored it, so a window could write an arrangement nobody asked for through
// a request the schema refuses; the wire refuses it now. A window that sent
// such an item is refused by a coordinator it was accepted by, which is the
// whole definition of the boundary this number draws.
// Version 85 preserves the parent shell's stderr across nested sudo launches
// by changing the embedded bash and zsh integration scripts.
//
// Version 86 (nocx-azlyh) adds serverpanel.install: the window asks this
// machine to download, verify and activate the panel's signed component when
// there is nothing to launch. It carries no session and no path — one verified
// component per profile — and its answer is either the activated version or the
// one reason nothing was activated.
//
// Version 87 opens a restored local pane at the directory it was left in: the
// local opener carries that directory and `restore`, and `open.params` no
// longer requires an ssh kind for it. A saved directory that has gone falls
// back to home rather than failing the open.
//
// Version 88 (nocx-y5jx1) adds serverpanel.close and gives bootstrap a typed
// bridge-version refusal, alongside the independent component install contract.
// Both changes had claimed 87 on their own branch; the merge gives the number
// to the one that moved second (ADR-0104).
//
// Version 89 (ALX-3350) is 88's wire with one description restated: what
// `vault.resetPreview.systemKeychainReachable` means when the build declares
// the OS keystore out of play (design D10). The answer such a build gives moved
// — "false" claimed secrets a reset could not remove, about a store the build
// never reaches — and a schema that still promised the old reading would be the
// contract lying about the field it defines. The bytes this fingerprint reads
// are the contract's, so the number moves with them; a window speaks to a
// coordinator that answers what this schema says (ADR-0104).
//
// Version 90 (ALX-3496) adds `theme` to serverpanel.bootstrap: the colour scheme
// the window has applied, so the panel's document starts in nocx's scheme
// instead of its own default. Optional, and its absence is a real answer — a
// window that sends nothing gets the document's default, which is what every
// frame did before the field existed — but a window that sends it and a
// coordinator that drops it are two programs describing different pictures, so
// the boundary moves.
//
// Version 92 (ALX-3494, nocx-rhppd) adds serverpanel.installProgress and
// requires an installId on serverpanel.install. Progress frames carry that
// ID so a window can attribute each byte count to the correct tab and
// install attempt. The wire combines this contract with the theme field
// already shipped in version 90. Version 91 was used on the install-progress
// branch before it included the theme field (ADR-0104).
// Version 93 (nocx-e6kmg.5) adds one value to `serverpanel.bootstrap`'s closed
// `reason` set: `davish outdated`, the answer for a component copy that verified
// and is older than the build's floor (ADR-st1sy0yd). Version 91 was used on the
// install-progress branch before it carried `theme`, and 92 gave `theme` its
// number (ADR-0104), so this change takes the next free one. The window draws the
// value as the download that replaces the copy; a window that did not know it
// would fall through to its generic card, and that is why the closure moving is a
// protocol change rather than a schema-only edit.
//
// Version 94 (nocx-e6kmg.8) requires the authenticated davish-panel-v4
// handshake before returning a panel bootstrap URL (ADR-95c7kv0s).
// Version 95 (nocx-7wm0z) identifies server panel approvals by operation id
// on the existing approval surface.
// Version 97 (nocx-9la6l) extends the credential prompt and SSH signing
// contracts with per-attempt passphrase questions and prompt withdrawal
// (ADR-zb1e12cx, ADR-0104).
// Version 98 fences coordinators that use helper ABI 50 for panel exec and
// byte streams (ADR-0104).
// Version 99 (nocx-helper-generation-hold-90zh5) grows the footprint result with
// the helper copies that can be retired and adds the operation that retires
// them, so a coordinator learns the age of the helper it is talking to before
// asking a far host to answer for it.
// Version 100 (nocx-e6kmg.25) follows helper protocol 52: fs.stat now answers the
// read/write decision the panel's file.access needs, and a coordinator still on
// 99 would keep a 51 helper alive underneath it. ADR-0104 makes this the
// number that replaces the coordinator when the helper ABI moves.
// Version 101 fences coordinators that send host-key algorithm preferences
// over helper ABI 53 (ADR-0104).
// Version 102 (nocx-e6kmg.29) reserves Server Panel Files downloads on the
// authenticated window connection before native save.
// Version 103 (nocx-e6kmg.35) fences coordinators that use helper ABI 54
// to create directories through the filesystem service (ADR-0104).
// Version 104 (nocx-e6kmg.36, over main's 103) carries BOTH surfaces that took
// 103 at the same time: main's — the helper ABI 54 directory creation and
// rename above (#1122, b424a093d) — and this branch's, an exact standing answer
// to a bound Server Panel approval. Two branches numbering one wire is the case
// the fingerprint cannot arbitrate by itself: both digests are real and they
// differ, so neither is the other's successor, and the number moves once more
// instead of either side being reverted. The golden was written over the MERGED
// tree and covers both sets of methods (ADR-0104).
// Version 105 (nocx-0mvpy.10) replaces the standing refusal's free-form English
// `reason` on agent.approvalRequested with a closed `code` the window translates
// in the reader's own language. A coordinator that still sends the sentence and
// a window that now expects a code are two programs describing the same question
// differently, so the boundary moves (ADR-0104).
// Version 106 (nocx-dms6u) reports the classified SSH loss in the
// reconnecting pane.connection observation (ADR-0104).
// Version 107 (nocx-e6kmg.21) distinguishes local component installation refusals.
// Version 108 (nocx-onzln) carries the panel sudo prompt and helper ABI 55.
// Version 109 (nocx-e6kmg.48) carries a refusal's code on notify.toast: the
// decision that refused a panel operation and the reason it did, so the window
// states the refusal in the reader's language instead of showing the English
// sentence this process minted.
// Version 110 (nocx-e6kmg.48) tells a refusal for want of approval apart from a
// refusal because nothing covers the operation: `unmatched` joins the closed
// list, so a window knows whether a standing answer it gave demands the
// question or whether it has never answered this shape at all.
// Version 111 (nocx-e6kmg.43): the v6 panel bridge adds file search and conditional
// removal, with helper protocol 56 for the removal operations.
// Version 112 (nocx-panel-exec-sudo-t3ohm) adds the v7 panel bridge and
// helper ABI 57 for one-command sudo grants.
// Version 113 adds the v8 panel bridge and helper ABI 58 for protected shell lines.
// Version 114 updates the open contract for a detached session retaining its size.
// Version 115 carries the subscriber's session.visibility report.
// Version 116 offers soft reconnection of a pane's existing remote helper bridge.
// Version 117 distinguishes a Stop without a safe target from a failed write
// in session.signalUndelivered (nocx-k5pc7).
// Version 118 adds dialog.upload and its native discovery reply (nocx-ktfvc).
// Version 119 publishes interrupt-safe zsh prompt and snapshot writes (nocx-rbuer).
// 122 (nocx-7dke5, ALX-4081): serverpanel.install gained the "component
// incompatible" reason so version/protocol mismatch is distinct from
// signature and SHA-256 verification failures (contracts/serverpanel.install.schema.json).
const ProtocolVersion = 122

// RequestHello is the request a launcher sends to learn which daemon is
// serving it. Naming every request rather than serving whatever arrives is
// what lets an unknown one be refused with a reason instead of silently
// ignored.
const RequestHello = "hello"

// RequestDrop asks the daemon to turn the absolute paths of a native window
// drop into upload sources, and to tell the tab's renderer about them
// (`files.dropped`).
//
// IT IS THE ONE REQUEST THAT CARRIES PATHS INWARD, and it may only do so
// because of where it arrives: this socket is a unix one, so the daemon knows
// the uid on the other end, and a webview cannot open one. The renderer is
// told a name, a size and an opaque ticket and never a path (design R2); the
// window process, which is this machine's own code, is the one party that may
// name a file, and this is the direction it names one in. Carrying the same
// paths over the control plane instead would hand every attached renderer the
// ability to ask the daemon to read a file of its choosing, which is exactly
// what R2 forbids.
const RequestDrop = "drop"

// Request is one line of the client-to-daemon direction.
type Request struct {
	Type string `json:"type"`
	// Client is who is asking. The daemon records nothing from it and
	// makes no decision on it in A1.0; it is here because the handshake
	// is symmetric by design (design §4) and a launcher that could not
	// state its own version could not be told it is mismatched.
	Client *ClientIdentity `json:"client,omitempty"`
	// Drop is the native window drop a RequestDrop carries: the absolute
	// paths Wails handed the window, and the attributes of the element they
	// landed on. Absent for every other request.
	Drop *DropRequest `json:"drop,omitempty"`
}

// DropRequest is one native file drop as the window process saw it.
//
// The attributes are carried verbatim rather than reduced to the two keys the
// mint reads: which attributes name a drop target is the mint's vocabulary
// (internal/transport), and a second copy of those key names here would be a
// second owner of it. Nothing is resolved here either — the daemon mints what
// it can and refuses the rest, so a target that names no tab is refused by
// the code that knows what a tab is.
type DropRequest struct {
	// Paths are the dropped files' absolute paths, as the platform reported
	// them. Never empty: a drop with no files is not a drop, and the daemon
	// refuses it rather than emitting an empty notification.
	Paths []string `json:"paths"`
	// Attrs are the dropped-on element's attributes.
	Attrs map[string]string `json:"attrs,omitempty"`
}

// ClientIdentity is the launcher's own build and protocol version.
type ClientIdentity struct {
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	BuiltAt  string `json:"builtAt,omitempty"`
	Protocol int    `json:"protocol"`
}

// Build identifies the binary the daemon was compiled from.
type Build struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"builtAt,omitempty"`
}

func (c ClientIdentity) build() Build {
	return Build{Version: c.Version, Commit: c.Commit, BuiltAt: c.BuiltAt}
}

// Hello is the four facts a client needs and cannot get any other way: who
// the daemon is (build and protocol), where its WebSocket is, and the
// capability that opens it.
type Hello struct {
	Build     Build  `json:"build"`
	Protocol  int    `json:"protocol"`
	WSAddress string `json:"wsAddress"`
	WSToken   string `json:"wsToken"`
}

// Response is one line of the daemon-to-client direction. Exactly one of
// the two fields is set: a refusal carries no payload, so a client that
// reads Hello without checking Error cannot mistake a refusal for an empty
// answer.
//
// This shape gets no schema in contracts/. That rule binds the JSON-RPC
// results the renderer decodes (AGENTS.md testing rule 5) and the renderer
// never sees this socket — it cannot open one. The wire test that matters
// here is the one that reads a real response off a real socket, which is
// what coordinator_test.go does.
type Response struct {
	Hello *Hello `json:"hello,omitempty"`
	Error string `json:"error,omitempty"`
}

// Backend is what the daemon's own transport looks like from here: an
// address to connect to and the token that opens it. Two methods rather
// than a *transport.WSServer, so this package neither imports the transport
// nor can reach anything else on it (AD-8).
type Backend interface {
	// WSAddress is the loopback TCP address the WS server is listening on.
	WSAddress() string
	// WSToken is the capability minted for this launch.
	WSToken() string
}

// Dropper is where a native window drop becomes upload sources. It is the
// same shape as the transport's own mint (SourceTicketStore.Dropped), so the
// composition root hands the store over unchanged — one owner of what a drop
// may become, not a wrapper that re-checks it.
type Dropper interface {
	// Dropped mints one source per readable file among paths and tells the
	// tab named in attrs what arrived. An error is the store's own sentence
	// and never names a path.
	Dropped(ctx context.Context, paths []string, attrs map[string]string) error
}
