package proto

import "strconv"

// Version is the protocol version the helper and the backend must agree on.
// A hello carrying another version is refused with exit code 42 before the
// helper writes anything to stdout (D5).
//
// It covers the whole wire contract, not the envelope alone: the frame types,
// the services, their ops, and the shape of every result. A reader that
// switches on any of those is reasoning about this number.
//
// # When it must be bumped (nocx-k6p18.11)
//
// Until the first generation is PUBLISHED, this number names what the
// protocol will turn out to be, and additions are part of its content rather
// than changes to it. nocx-k6p18.1 added a frame type and nocx-k6p18.3 added
// a whole service with three ops without bumping, and both said so: bumping
// would have refused every dev helper for no gain, because nothing was
// deployed to gain it against.
//
// From the first publish that argument is spent, and the rule is the strict
// one: ANY change to a frame type, a service, an op or a result shape gets a
// bump. Installs are content-addressed and immutable, two generations are
// resident at once, and one lingers as long as it holds a session — months.
// So a published number is a fact other binaries reason about, and anything
// added under it silently redefines what they think they agreed to.
//
// The bump is also what lets two protocol versions coexist on one host:
// internal/helper/deploy keys the install directory by this value (D7), so a
// new version installs beside the old rather than over it, and a generation
// still holding a session keeps the binary it was started from.
//
// This is 2 rather than 1 because the wire grew a frame type and a service
// after 1 was written, and the deploy work is where a published number starts
// to bind (nocx-6ojko).
//
// This is 3 rather than 2 because the wire grew the `ssh` service — a forward
// probe op, four reverse ops the helper asks the coordinator, and the three
// refusals a helper's dial can end in (no_auth_channel, vault_sealed,
// needs_interactive) — together with the frame direction they need: reverse
// requests, which a generation speaking 2 would answer as an unexpected frame
// and drop, hanging the helper that asked (nocx-50w7p.2). Two peers that
// disagree about this number refuse each other at hello in both directions,
// which is what makes the bump the whole of the compatibility story.
// This is 4 rather than 3 because the wire grew the PROXIED-CHANNEL plane:
// the `open` and `close` ops on the same `ssh` service, and the
// TypeChannelData frame type with the ChannelID identity its bytes are keyed
// by (nocx-50w7p.3). The frame type is the half that makes the bump
// unavoidable rather than tidy — the decoder treats an unknown type byte as
// garbage and rescans one byte at a time, so a generation speaking 3 would
// resync THROUGH a live sftp stream instead of dropping one frame — and the
// two ops are the half that makes it honest: a helper that cannot open a
// channel answers `unknown_op`, which a coordinator would have to read as
// "this machine's helper is older than this app" (nocx-50w7p.2's rationale,
// one generation on).
//
// This is 5 rather than 4 because the wire grew the FORWARD plane: the
// `direct-tcpip` channel kind (with the `target` a direct channel needs),
// the `forward` and `unforward` ops for a listener on the far side, and the
// two notifications that carry a forwarded connection and the end of the
// listener it arrived on (nocx-50w7p.8). One op added would have been
// answerable as `unknown_op`, which is a sentence a coordinator can act on;
// the `target` FIELD on `open` is not — an older helper builds its params
// schema from the same struct this one does, accepts the field, and ignores
// it, so a direct-tcpip open would be answered as a subsystem one and the
// caller would have a channel to the wrong thing. That is the half that makes
// this a bump rather than an addition, and the two new ops are the half that
// makes it honest.
//
// This is 6 rather than 5 because the wire grew the SSH PANE: the `spawn-ssh`
// op, and with it a launch record that is a discriminated union — a session
// whose process is a shell channel on a connection the helper dialed carries
// no pid, no pgid and no cwd, because this machine has no such facts about it
// (nocx-50w7p.4). The launch record is the half that makes the bump
// unavoidable rather than tidy: `sessionEntry` is `additionalProperties:
// false` on both sides, so a generation speaking 4 REJECTS an entry carrying
// `kind`, and one speaking 5 answers a `spawn` with a shape a 4-reader cannot
// read — the two cannot be told apart by anything less than the number. The op
// is the half that makes it honest: a 4-helper answers `unknown_op`, which a
// coordinator reads as "this machine's helper is older than this app"
// (nocx-50w7p.2's rationale, two generations on).
//
// This is 7 rather than 6 because the wire grew the NAMED PROBES and the lease
// they run on: `lease`, `unlease`, `uname`, `home`,
// `completion` and `command-names` on the same `ssh` service (nocx-50w7p.9).
// The added ops would each have been answerable as `unknown_op`. The bump
// marks a change in where probes run. With these ops,
// every shell command the coordinator used to compose is now composed by the
// helper from internal/remoteprobe. A coordinator speaking 6 has no ops to ask
// these questions with and would fall back to its own dial — which is the state
// the owner's invariant exists to end — and a helper speaking 6 answers
// `unknown_op` to every one of them, which a coordinator reads correctly as
// "this machine's helper is older than this app" rather than as a host that
// refuses probes. The generation boundary is what makes that reading safe
// instead of a guess.
// This is 8 rather than 7 because the wire grew the EXEC LANE: the `lane` op,
// which is how the git-over-a-remote-helper bridge rides a connection the
// helper dialed (nocx-50w7p.10), and two shape changes that ride with it. The
// op is the half that degrades: a 7-helper answers `unknown_op`, which the
// coordinator reads as "this machine's helper is older than this app" — the
// same sentence, one generation on. The shapes are the half that does not: a
// lane's far end is a PROCESS, so `ssh.channel-closed` grew the `exit` field
// the coordinator's own exec lane read to tell "no helper is serving that
// generation" from "the host did not answer with our helper", and
// `ssh.probe`'s result grew the fingerprint and the host-key evidence the
// settings surface stores and the accept sheet renders — neither of which a
// 7-reader would reject politely, since `additionalProperties: false` means it
// accepts only what it was built with. Two peers that disagree refuse each
// other at hello in both directions, which is what makes the number the whole
// of the compatibility story.
//
// This is 9 rather than 8 because the wire grew the ROUTE and the PROMPT: a
// destination may now name the hosts it is reached through (`jumps`, each with
// its own credential reference and its own storage identity) and the address a
// host key is STORED under (`knownHostsAddr`), `authKind` grew the
// `interactive` member whose questions a helper relays to a person, and the
// `prompt` reverse op is how it asks (nocx-50w7p.11). The shapes are the half
// that makes this a bump rather than an addition: `additionalProperties: false`
// means an 8-helper REJECTS a destination carrying `jumps` — a jump-routed
// connection would not degrade into a direct dial, it would not dial at all,
// and a person would see a protocol failure where they asked for a host — and
// an 8-helper reads `auth: "interactive"` as a kind it does not know and
// refuses it, which is the right answer arriving one generation early. The op
// is the half that makes it honest: an 8-helper answers `unknown_op` to
// `prompt`, which a coordinator reads as "this machine's helper is older than
// this app". Two peers that disagree refuse each other at hello in both
// directions, which is what makes the number the whole of the compatibility
// story.
//
// This is 10 rather than 9 because the wire grew a FIELD on two frozen ops, and
// a field is the half that cannot be added: `session.spawn.params` and
// `session.spawn-ssh.params` gained `agentToolEndpoint` — the caller's own
// tool endpoint on this machine, which the pane's tool connections belong to
// (nocx-50w7p.18). It replaces a value the daemon read once from the
// environment of whichever coordinator started it, which was wrong the moment
// a second coordinator rode the same generation (D12): the daemon is keyed by
// generation, its callers are not, and a pane's tool connections belong to the
// coordinator that OPENED the pane.
//
// The reason is the freeze's own rule and not tidiness. Both shapes are
// `additionalProperties: false`, so a 9-helper builds its params schema from
// the same struct this one does, REJECTS the payload carrying the field, and
// answers `bad_params` — a sentence about the request, which is a lie: the
// request is well-formed and the helper is old. Bumping makes the two peers
// refuse each other at hello in both directions, which is the honest reading,
// and installs the new generation beside the old one (D7) so a session still
// holding the old binary keeps it.
//
// This is 11 rather than 10 because the wire grew the KEY QUEUE: `ssh.identity`
// no longer carries one `credential` plus one `publicKey` for key auth, and
// carries an ordered `keys` list instead, each entry a public half beside the
// reference the coordinator signs through (nocx-50w7p.19). The SHAPE is the
// half that makes this a bump rather than an addition: `additionalProperties:
// false` means a 10-helper REJECTS an identity carrying `keys` — a key-auth dial
// would not degrade into a single-key one, it would not dial at all, and the two
// ordinary setups the change is for (a profile naming no credential, an agent
// holding several keys) would be refusals arriving as protocol failures. The
// password half is unchanged in meaning, so an 11-helper reading a password
// identity behaves exactly as before; what no generation can do is read the
// other's key auth, and only the number tells them apart. Two peers that
// disagree refuse each other at hello in both directions, which is what makes
// the number the whole of the compatibility story.
// This is 13 rather than 12 because the wire grew TWO FIELDS and an OP for the
// far pane's tool surface (nocx-e2bws). `session.spawn.params` gained
// `agentToolToken` — the bearer the pane's agent presents to be admitted — and
// `session.spawn-ssh.params` gained it too together with `agentToolsAbsent`,
// the reason a pane has no tool surface at all: the owner's decision of
// 2026-09-14 makes agent orchestration a feature of hosts with an installed
// helper, so the case that gets nothing now says so in the shell's own
// words. The `ssh` service gained `tool-socket`, the listener a far host's
// agent dials into the coordinator that opened the pane. The FIELDS are the
// half that cannot be added: both spawn shapes are `additionalProperties:
// false`, so a 12-helper REJECTS a payload carrying either and answers
// `bad_params` — a sentence about a request that is well-formed, spoken by a
// helper that is old. The OP is the other half for the same reason one
// generation on: a 12-helper answers `unknown_op`, which a coordinator must
// read as "this machine's helper cannot serve a pane's tools", and the number
// is what tells it that before it tries. Two peers that disagree refuse each
// other at hello in both directions, which is what makes the number the whole
// of the compatibility story.
//
// This is 14 rather than 13 because the wire grew the ONE-SHOT WRITE PATH:
// `snapshot`, `target`, `intent`, `intent-status` and `access-bump` on the
// `session` service (nocx-6q1uh.6) — a coordinator classifies a screen, mints
// a bounded one-shot token from it, and spends that token exactly once
// through the commit point. Five ops added would each have been answerable
// as `unknown_op`, and the bump is taken anyway because of what they mean
// together: a 13-helper has no targeted, revocation-safe write at all, and a
// silent fallback to whatever this generation still writes with would defeat
// spec §7.2's "revocation that cannot be outrun" — a coordinator must learn
// it is talking to an older helper at hello, not by watching a bump it sent
// go unacknowledged forever. Two peers that disagree refuse each other at
// hello in both directions, which is what makes the number the whole of the
// compatibility story.
// This is 15 rather than 14 because the wire grew keepalive: `session
// .spawn-ssh.params` gained `keepaliveIntervalMs` and `keepaliveCountMax`
// (the count max has since been retired with design §5.3, which replaced "N
// missed intervals" with a fixed soft deadline; the interval stayed),
// and the `session` service gained the `liveness` event (nocx-y6fh7 item 6).
// The helper is the party holding the ssh connection since ADR-0057, so it
// is the only party that can arm a prober against it at all — greenfield, so
// there is no compatibility path for an older generation to fall back to: a
// 14-helper silently runs no prober, which is exactly the defect measured
// (ssh-reconnect.spec.ts:200 and :297, a silently dead or slow connection
// offering nothing because nothing was watching it), and the params field
// being additionalProperties:false means a 14-helper REJECTS the payload
// outright rather than accepting it and ignoring the two fields — a
// coordinator must learn it is talking to a generation with no keepalive at
// hello, not by waiting out a silence the old helper was never going to
// report. Two peers that disagree refuse each other at hello in both
// directions, which is what makes the number the whole of the compatibility
// story.
//
// Nothing has shipped at 15, so the round that follows widens it rather than
// bumping again (nocx-y6fh7, round 3): `ssh.destination` gained
// `connectionName` and `profileId` — both echoed back unchanged on the new
// `password-prompt` reverse op, which is how a person-asked PASSWORD
// correlates to the connection it belongs to and reaches the coordinator's
// existing "Password for {profile}" ask (ADR-0017) instead of the bare
// `prompt` relay, which stays the server's own keyboard-interactive
// questions and nothing else. And `session.spawn-ssh`'s exit status gained
// `cause`, a closed set naming WHY a session ended: a keepalive giving up is
// connection loss, not a clean exit, and `cause` is what lets ExitOutcome
// tell that apart from the far side hanging up with no status at all
// (TestAChannelLostMidSessionEndsTheSessionWithAStatus), which stays exactly
// as it was.

// This is still 15, widened in place for the same reason: the `session`
// service gained `lifecycle-complete`, the op by which the coordinator
// carries an ALREADY-AUTHENTICATED completion down to the session that owns
// the pane (owner decision 2026-09-19 — authentication does not move). The
// op is the half that degrades by generation: an older generation answers
// `unknown_op`, which the coordinator reads as "this machine's helper is
// older than this app" and keeps relaying the lifecycle bytes without the
// downlink. Nothing shipped at 15 carries a session entry or a spawn result
// the op changes, so no shape moved with it.
// This is still 15, widened in place for the same reason: the wire grew the
// SCREEN plane, `TypeScreenFrame` — its identity, header and continuation
// are decided in ADR-0073
// (docs/decisions/0073-the-screen-frame-is-keyed-by-its-session-and-its-reader-and-continues-on-its-own-carrier.md).
// A generation that does not know the type byte would resync THROUGH a live
// screen stream rather than drop one frame, which is why the byte is
// announced here even widened in place.
// This is still 15, widened in place for the same reason: the wire grew the
// ROW STREAM plane, `TypeOutputRows` and `TypeIntervalEnd` — the rows a
// session's runtime hands over as they leave the screen, and the interval
// end markers that close them (nocx-2v80t.3.6). Their identity and header
// follow the screen frame's own (ADR-0073), and the bytes announce here for
// the reason the screen byte did: a generation that did not know the type
// bytes would resync through a live row stream rather than drop one frame.
// This is still 15, widened in place for the same reason: `session.resize
// .params` and both spawn shapes gained `xpixel` and `ypixel` — the client's
// cell metrics in TIOCSWINSZ's whole-text-area DEVICE pixels, which the
// helper decodes into the per-cell metric the runtime commits and every
// published frame carries (nocx-zg3k3.2.9, review round 1). Zero means unmeasured and is the shape
// every older caller already sent. Nothing has shipped at 15, so the round
// that follows widens it rather than bumping again.
// This is still 15, widened in place for the same reason: the wire grew a
// THIRD member of the row stream plane, `TypeClearBoundary` — one sighted
// erase-saved-lines, on the same ordered carrier the rows and their end
// markers already share (nocx-2v80t.3.17). It carries no row index and no
// document, only the header the other two already announce here, and the
// byte is announced for the reason theirs was: a generation that did not
// know it would resync through a live row stream rather than drop one frame.
// This is still 15, widened in place for the same reason: the interval end
// document gained `noFence`, whether the runtime settled the interval
// without its fence (nocx-2v80t.3.29), and `session.lifecycle-entered` its
// `entry` identity (nocx-2v80t.3.28). Nothing has shipped at 15.
// This is still 15, widened in place for the same reason: the rows document
// gained `incomplete`, the helper's one marker that its row buffer overflowed,
// and both spawn shapes `rowBufferBytes`, the person's bound on that buffer
// (nocx-2v80t.3.36). Nothing has shipped at 15.
// This is still 15, widened in place for the same reason: the session
// service gained `set-scrollback`, the op by which the coordinator applies
// the person's scrollback budget to a RUNNING session's emulator, and both
// spawn shapes gained `scrollbackLines`, the budget read at spawn
// (nocx-zg3k3.10.1). The op is the half that degrades by generation: an
// older generation answers unknown_op, which the coordinator reads as "this
// machine's helper is older than this app" and tolerates — the pane keeps
// the budget it was spawned with. The field rides the same reasoning that
// widened the spawn shapes twice already at 15, and nothing has shipped at
// 15 to reject it.
// This is still 15, widened in place for the same reason: the session service
// gained `history-page`, one page of a session's live scrollback read as the
// emulator holds it (nocx-zg3k3.10.3). An older generation answers
// `unknown_op`, which the coordinator reads as "this machine's helper is
// older than this app" — a pane whose history cannot be paged, which is a
// fact about the generation and not about the session. Nothing shipped at 15
// carries a shape the op changes, so nothing moved with it.
// This is still 15, widened in place: `TypeOutputStartRow` adds the VT output
// mark's absolute row position as another event on the ordered row plane. The
// mark carries position only; authenticated lifecycle Start remains its own
// authority-bearing channel, and the frame byte is recognized before any
// helper generation can scan through it as garbage.
//
// This is 16 rather than 15 because session.intent now carries structured
// interactive pane input as well as token-bearing automation intents. The new
// `interactive` discriminator allows the same owner/encoder path to accept a
// controller's key, text or paste without a screen target, while always
// checking the observed access epoch; a 15-helper rejects the new field under
// additionalProperties:false, and cannot provide the controller input path.
// The row mark above was added at 15 without a bump and the intent field
// cannot be, so the number moves here and only here.
// This is 17 rather than 16 because TypeSessionEffect gained the notification
// title as a separately length-prefixed field beside its body (ADR-0047 §2.2).
// A 16-helper would decode the title bytes as body text, silently changing the
// notification, so the hello fence and side-by-side install are required.
// This is 18 rather than 17 because TypeSessionEffect now carries the exact
// PTY byte offset of OSC 133 B. A 17-helper would read the offset bytes as the
// kind and title length, so the peers must be fenced before either sends data.
// This is 19 rather than 18 because TypeSessionEffect now carries the public
// episode ID for a nonce-free recovery sighting alongside that byte offset
// (nocx-zg3k3.14.3). An 18-helper would misread the changed header, so the
// peers must be fenced.
// This is 20 rather than 19 because TypeSessionEffect now carries a full-frame
// revision lower bound for promptBoundary, used to order the effect after an
// offered same-session screen snapshot. A 19-helper cannot decode this header.
// This is 21 rather than 20 because TypeSessionEffect gained the
// commandSnapshot kind. A 20-helper rejects its kind value, so both peers must
// fence the new typed session-local command state at hello.
// This is 24 rather than 23 because the `ssh` service gained an op: `inflate`
// asks a host to decompress a file the install has already written, so the
// helper install can send the artifact's own ~5 MB instead of the 15.3 MB
// decompressed helper (nocx-evj4b.1.3). Nothing about it changes a shared
// shape — the params and the result are a path and a command's exit status —
// but the op IS the agreement: a 23-helper answers `bad_params` for an op it
// does not have, which is a sentence about the request and a lie about the
// helper, and the install would spend a compressed upload finding out. The
// strict rule applies because a generation is published: the number moves, the
// install lands beside the old one, and the peers fence at hello.
//
// This is 23 rather than 22 because the wire's SCREEN CELL gained a field, and a
// field on a frozen shape is the half that cannot be added: `screenCell` is
// `additionalProperties: false` on both sides, so a 22-helper REJECTS a frame
// whose cells carry `faint` and answers `bad_params` — a sentence about the
// request, which is a lie, because the request is well-formed and the helper is
// old. What the field carries is the one thing a rule reading a screen through
// this ABI could not otherwise know: whether a cell was drawn FAINT. The
// coordinator holds no emulator to derive it from (ADR-0066), so without it a
// rule can recognise an agent's own grey prompt suggestion only by its WORDS —
// a spelling the agent may change, and a sentence a person is free to type,
// measured 2026-10-18 reading both alike as an empty box (nocx-xn63t.6.56,
// ADR-0090). Two peers that disagree refuse each other at hello in both
// directions, which is what makes the number the whole of the compatibility
// story, and no shim reads one shape as the other: a generation that cannot
// state the rendering does not answer this coordinator at all.
// Version 25 adds sessionIdleDays to the closed spawn and spawn-ssh params
// (nocx-wkjdb, ADR-v7xk8mq8). Older generations retain their previous lifetime
// policy and cannot negotiate this protocol; no compatibility shim is used.
// Version 26 REMOVES a frame type: the keepalive frame (9) was handled at both
// ends of the wire and sent by nobody, so it was deleted rather than left as a
// handler no producer reaches (nocx-oalo1.3.2). The closed set a reader
// switches on is part of this number, so the number moves: a 25-generation
// that still recognised 9 would have no reason to refuse it, and two peers
// disagreeing about the set is exactly what hello exists to catch.
//
// This is 27 rather than 26 because the wire grew a CONNECTION vocabulary
// (nocx-oalo1.5.3): the `connection` op, which answers which supervisor a
// destination's shell will ride before any socket exists, and the
// `connection-state` notification, which revises that supervisor's state for
// the pane's whole life. The op is the half that degrades: a 26-helper answers
// `unknown_op`, which a coordinator reads as "this machine's helper is older
// than this app" — and that is exactly the refusal a coordinator needs, because
// a pane with no connection state would be a blank head rather than a wrong
// one. The event is the half that does not: a 26-coordinator has no handler for
// a notification it did not expect, drops it, and loses no state it ever had.
// The bump is taken anyway, and the freeze's own rule is why: a generation
// whose closed set of events differs is a generation that disagrees about what
// the wire carries, and hello is where that is decided rather than discovered.
// Nothing has shipped at 26, so the two peers this fences are both ours; the
// number moves now so that the generation after this one inherits a truthful
// statement rather than a widened one.
// This is 28 rather than 27 because the wire grew the RECONNECT's two halves
// (nocx-oalo1.5.4): the `disconnect` op, which closes the connection a
// destination rides so the shell that follows dials afresh rather than joining
// a stalled flow, and a `reconnect` field on `session.spawn-ssh.params` that
// asks for exactly that before the shell is opened.
//
// The FIELD is the half that cannot be added: both spawn shapes are
// `additionalProperties: false`, so a 27-helper REJECTS a payload carrying
// `reconnect` and answers `bad_params` — a sentence about a request that is
// well-formed, spoken by a helper that is old. The op is the half that
// degrades: a 27-helper answers `unknown_op`, which a coordinator reads as
// "this machine's helper is older than this app" — and that refusal is the one
// that stops a reconnect from becoming a second shell on a stalled connection.
// Two peers that disagree refuse each other at hello in both directions, which
// is what makes the number the whole of the compatibility story.
// Version 29 adds hostKeyFingerprint to the frozen ssh.lease, ssh.open and
// ssh.lane params, and the host-key-pin-mismatch refusal for an acquired connection
// whose key differs from the caller's accepted key. A 28-helper rejects the
// new params under additionalProperties:false, so peers must fence at hello.
//
// This is 30 rather than 29 because the wire grew the CONNECTION TABLE
// (nocx-oalo1.6.2): the `connections` op, which subscribes a coordinator to
// every connection this helper holds and answers them as a list, and a
// `generation` field on the connection observation, which says which LINK the
// observation is about.
//
// The op WOULD be the half that degrades — an older helper answers
// `unknown_op`, which a coordinator reads as "this machine's helper is older
// than this app" — but hello is what actually answers it: a 29-helper does not
// admit a 30-coordinator, so the op-level refusal is the fallback for a
// generation that ever grows an op without moving the number, not a path two
// shipped peers take. The FIELD is the half that must be fenced: a
// 29-coordinator is handed an event whose `additionalProperties: false` forbids
// `generation` and refuses it, which would cost it every connection state it
// has, not the one fact it did not ask for. A field on a frozen shape is the
// half that must be fenced at hello, so the number moves; and the generation is
// not derivable on the receiving side (a `reconnecting` overtaken by
// `connected` reads as one `connected`), which is why the field has to exist at
// all.
//
// This is 31 rather than 30 because the wire grew a SERVICE (nocx-oalo1.12.2):
// `fs`, whose five read ops — `root`, `stat`, `list`, `canonical` and `read` —
// are how a coordinator reads a host's filesystem through this helper instead
// of opening SFTP on the connection itself (ADR-727g63tr, design §5.10). Every
// op is one a 30-helper answers `unknown_op` to, and that is the half that
// must not be misread: the refusal means "this machine's helper is older than
// this app" — the same sentence every generation boundary states — and not
// "this host refuses files", which is what a person would be told by a panel
// that read the empty answer as a permission problem. The service is also the
// closed set of ops a reader switches on, and two peers that disagree refuse
// each other at hello in both directions, which is what makes the number the
// whole of the compatibility story. Later expansions move this number again
// because published generations keep their wire contracts.
//
// This is 32 rather than 31 because the wire grew the WRITE SESSION
// (nocx-oalo1.12.3): `write-open`, `write`, `write-commit` and `write-abort` on
// the same `fs` service, and with them the expectation a commit is checked
// against and the outcome it answers. Four ops added would each have been
// answerable as `unknown_op`, and the bump is taken anyway because of what they
// mean together: a 31-helper has no conditional write at all, and a caller that
// read an unchanged answer from it would be reading a refusal — "this machine's
// helper is older than this app" — as "the file was fine to overwrite". The
// other half is the SHAPE: an outcome carries `current` and a `version`, both
// `additionalProperties: false` on their own terms, and a generation that never
// answered an outcome would not be reaching for this one. Two peers that
// disagree refuse each other at hello in both directions, which is what makes
// the number the whole of the compatibility story.
// This is 33 rather than 32 because the wire grew the WRITE-SESSION JOURNAL's
// reader (nocx-oalo1.12.4): `inventory` on the same `fs` service, whose answer
// names every temporary an earlier generation left behind and could not
// delete. The op alone would have been answerable as `unknown_op` — a sentence
// a coordinator reads as "this machine's helper is older than this app" — and
// the bump is still taken, for the reason 32 took it: a generation whose closed
// set of ops differs is a generation that disagrees about what the wire
// carries, and hello is where that is decided rather than discovered. The
// second half is the ANSWER's shape: `stranded` is a list whose empty case must
// be `[]` and never `null`, and a 32-generation has no op to ask it with, so
// there is no shape to misread — only a question that never gets asked, and a
// coordinator that would then report a host whose leftovers it never saw.
//
// This is 34 rather than 33 because fs.stat now records the same object's
// size and dev:ino. A ranged download must pin both before its first read:
// matching only the lengths lets a replacement supply a different file.
// `identity` is a required field on a frozen response, so hello must fence a
// peer that cannot send or accept it. The next fs.watch extension moves the
// number again (nocx-oalo1.12.10).
//
// This is 35 rather than 34 because the wire grew a SERVICE (nocx-oalo1.13.2):
// `ports`, whose single `sample` op answers the listening sockets of the host
// the helper is deployed to, read by that host's own tools. It is the far
// helper's half of port discovery — the ladder and its parsers moved into
// internal/portsprobe in .13.1, and this is the op a coordinator asks them
// with.
//
// Every op of it is one a 34-helper answers `unknown_service` to — there is no
// service by that name at all — and that is the half that must be read
// correctly: the refusal says "this machine's helper is older than this app",
// the same sentence every generation boundary states, and not "this host has
// no ports", which is what a panel would be told by a reader that treated an
// empty answer as an empty host. The states the op answers with are NOT a
// refusal at all: a host with no port tool is `unavailable`, an ANSWER, so the
// connection's helper axis stays `serving` and Git and Files keep working on
// the same connection (design scenario 8). The number moves because a
// generation whose closed set of services differs is a generation that
// disagrees about what the wire carries, and hello is where that is decided
// rather than discovered. The next expansion — `fs.watch` in .12.10 — moves it
// again, by the same rule.
//
// "36" removes the named SSH port probe. The coordinator now samples TCP
// listeners through the ports service on the connection's far helper.
//
// Version 37 adds fs.watch, fs.unwatch and fs.changed (nocx-oalo1.12.10).
// A version 36 helper would reject the watch request as an unknown operation.
// It also cannot send fs.changed. The hello handshake fences that generation
// before a coordinator can subscribe and treat the missing change events as
// a quiet directory.
//
// Version 38 carries the known_hosts refusal across this wire (nocx-oalo1.7.1).
// A store that does not parse is answered by the coordinator with the code
// `known-hosts-invalid` and the file and line in its details, and this
// generation is the one that rebuilds it into ssh.ErrKnownHostsParse and so
// fails the dial closed with no retry. A version 37 helper does not know that
// code: it would forward the refusal as an ordinary failure, the carrier would
// read it as a lost link, and a file nobody can read would be re-dialled until
// somebody stopped it. The reverse direction alone is enough to move the
// number by the rule the other comments state.
//
// Version 39 adds shellReady to the SSH connection event and table. An older
// coordinator rejects the new field, and a coordinator waiting for it cannot
// infer readiness from an older helper's plain-shell protection count.
//
// This is 40 rather than 39 because the session service grew an OP
// (nocx-oalo1.8.7): `close-claimed-session`, which settles the spawn a durable
// claim recorded by the idempotency key that claim was written under. A
// 39-helper answers `unknown_op`, and that is the sentence a coordinator
// already reads as "this machine's helper is older than this app" — the claim
// is then left standing for a later start, which is the conservative answer
// and the only one that cannot close somebody else's shell. The number moves
// because a generation whose closed set of ops differs is a generation that
// disagrees about what the wire carries, and the rule every bump above states
// applies unchanged: the generation is published, installs land beside one
// another, and hello — not discovery — is where the disagreement is settled.
//
// Version 41 adds `reused` to the spawn REPLY (nocx-oalo1.8.8). A spawn that
// answers an idempotency key already held returns the session the first
// attempt made, and a 40-helper omits the fact. A coordinator that reads the
// omission as "fresh" would close a shell somebody is using when its own
// attach failed; reading it as "reused" would leak a shell it had just
// spawned. The field is optional on the wire and the reply says which it is,
// which is why only a generation that knows the key can be trusted with the
// rollback — hence the bump.
// Version 42 adds the local helper's typed system SSH launch to spawn.
// Version 43 allows a helper to withdraw a pending reverse request.
// Version 44 adds host-owned sudo tickets and their reverse requests.
// Version 45 adds the `services` service: one listing of the host's units, for
// the Services panel (ALX-3108). A 44-helper answers `unknown_service`, and
// that is the sentence a coordinator already reads as "this machine's helper is
// older than this app" — the panel then says the helper is required instead of
// drawing an empty list.
// Version 46 answers that listing with the command's exit status and its
// UNPARSED text, which is what the panel's child consumes: it parses, filters
// and sorts itself, so a parsed list on the wire was a shape the child would
// have had to trust and could not.
// Version 47 replaces services.list with the named systemd operation.
// Version 48 carries file metadata and atomic no-replace rename.
// Version 49 echoes the coordinator's pane-open attempt ID and context on
// ssh.sign for config-named encrypted IdentityFile passphrases (ADR-zb1e12cx).
// Version 50 carries panel exec and byte streams in place of the
// Services-only systemd operation.
// This is 51 rather than 50 because the wire grew the GENERATION RETIREMENT
// (nocx-helper-generation-hold-90zh5): a helper of this generation takes an
// exclusive lock for its whole life and answers a named retirement that renames
// its directory into a tombstone, so a generation a live session needs cannot
// be deleted under it. With it came `stop`, which ends a daemon that holds no
// session — what a caller about to retire the tree asks, because a daemon that
// never owned a session holds its generation's lock for the whole
// connected-idle bound without holding any work, and asking it to end is the
// only answer that turns that into a fact about sessions rather than a race
// with a process that is leaving. A daemon with a session refuses with its own
// code (`sessions_active`), so a caller cannot read the refusal as agreement.
// Two peers that disagree refuse each other at hello in both directions, which
// is what makes the number the whole of the compatibility story.
// Version 52 adds the host user's read/write mode decision to fs.stat.
// Older peers cannot answer file.access without guessing the remote identity.
// Version 53 carries coordinator-selected host key algorithm preferences.
// Version 54 adds fs.mkdir, which creates one directory entry.
// Version 55 binds privileged panel streams to the existing reverse sudo exchange.
// Version 56 adds fs.plan-remove and fs.remove for conditional removal.
// Version 57 carries a one-command sudo grant for panel.exec.
// Version 58 carries protected shell lines and a single root marker for panel.exec.
// Version 59 adds session.screen-visibility for background frame scheduling.
const Version = "59"

// FirstLegacyUpdateVersion is v0.8.1’s protocol, the oldest supported by upgrade cleanup.
const FirstLegacyUpdateVersion = 25

// IsLegacyUpdateVersion bounds the frozen hello and close-session exchange.
func IsLegacyUpdateVersion(version string) bool {
	n, err := strconv.Atoi(version)
	current, curErr := strconv.Atoi(Version)
	return err == nil && curErr == nil && n >= FirstLegacyUpdateVersion && n < current && version == strconv.Itoa(n)
}
