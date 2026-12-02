# ADR-tyekqwf3 — A background helper install draws one row, and it has no Cancel

- **Status:** Accepted (stage `nocx-oalo1.8`, task `nocx-oalo1.8.6`; supersedes the
  row-shape and Cancel rule of §8 in [ADR-8eej3e66](8eej3e66-every-operation-is-catalogued-with-its-lifetime-and-busy-is-not-an-answer.md)
  for `internal.helper.install` alone)
- **Date:** 2026-11-29
- **Related:** [ADR-8eej3e66](8eej3e66-every-operation-is-catalogued-with-its-lifetime-and-busy-is-not-an-answer.md)
  (the operation catalogue and §8, "what a person sees"),
  [ADR-727g63tr](727g63tr-the-far-helper-is-a-fact-of-the-connection-and-panels-reach-the-host-only-through-it.md)
  (the helper is a fact of the connection; its axis is the connection's to publish),
  `contracts/operation.row.schema.json`, `internal/farhelper`,
  `internal/helper/deploy`'s two stages.

## Context

`internal.helper.install` has been declared `RowAlways` since the catalogue was
written, and §8 said a row is a person's call past two seconds, work a person is
watching, or a stuck failure domain — with one Cancel on every item, and a
finished entry only for a transfer. The producer those words were waiting for was
first drawn as a row inside the request that caused the install, and
`nocx-oalo1.8.2` removed that surface: the install is not the request's work.

It is the CONNECTION's work. The far helper's availability is decided per
connection, in the background, by the host's mode, the machine's consent, the
platform and the probe (`internal/farhelper`, ADR-727g63tr); a pane's open merely
makes the install likely, and the decision goes on running after that tab closes.
The install itself has two measurable stages — `copying`, which moves counted
bytes, and `checking`, which counts nothing — and it can end by succeeding, by a
refusal, or by a mode or consent change that displaces the attempt while a remote
write is still in flight.

Three §8 rules do not survive that shape:

- **"A row exists for work a person is watching, or a call past two seconds."**
  The install may begin while no tab is in front, and a person coming back
  mid-install must be able to see it. The catalogue already answered this with
  `RowAlways`: the row exists from the first measurable step, which is the first
  byte of the copy.
- **"One cancel each item owns."** There is nothing honest for Cancel to do.
  Stopping the work means changing the host's mode or the machine's consent, and
  both are the connection's decisions (ADR-727g63tr). A cancel call would be a
  second owner of the same question and could not stop a copy whose SFTP write is
  stuck — the one moment a person would press it.
- **"A wait row leaves no finished entry; only transfers have an outcome worth
  keeping."** The install's outcome is already on the connection's axis
  (`pane.connection.helper`), which says whether the helper serves and what to do
  if it does not. A finished row would be a second, staler report of it.

## Decision

**One notification, `operation.row`, three events.** `started` and `progress`
carry the whole row — an opaque `operationId` naming one attempt, a `revision`
monotonic within it, `kind: "install"`, the catalogue's `title`, the machine's
display name, the `stage`, and `done`/`total` where `total` zero means the stage
is not measurable. `ended` carries the identity and nothing else. Each branch has
explicit `required` fields and `additionalProperties: false`; no path, secret or
raw error crosses the wire.

**The row begins at the first `copying` step, at a zero counter if that is where
the install is**, and an already installed helper produces no row at all: the
install seam is never asked, or the deploy's `Ensure` finds a complete tree and
reports nothing. Exactly one removal follows a row that was shown, on success,
on refusal, on a mode or consent change, and on cancellation — and a cancelled
attempt loses the row without waiting for the stuck remote write, because the
entry that owns the attempt removes it and the write's own goroutine is
cancelled separately.

**The fence is at the publication boundary.** The progress callback carries the
connection generation, the decision revision and the work id the attempt started
under; a callback whose numbers no longer name the entry's current work is
dropped, so a late frame neither brings a row back nor changes a newer one.
Intermediate progress is coalesced to a change of stage or of whole percentage:
the counter moves every 256 KiB and a frame per chunk is noise.

**The row is the backend's and survives a socket.** The transport keeps the last
state of every live row and reconciles a new socket once, at registration:
under the same order as start and end it subscribes the socket and takes the live
ids, then replays each as `started` with its current state — re-checking, under
that order, that the row is still live — one row at a time, each after the
previous has left the connection's one reserved FIFO. Nothing is replayed while
holding a lock a socket write could wait on, and nothing is sent on the install
path.

**The renderer draws and decides nothing.** `install-operations.ts` is a source
of `Operation` rows with `kind: 'install'` and `cancel: null`, registered before
the dispatcher starts. A `progress` is applied only for a live operationId and a
newer revision; on a socket break the renderer clears its rows and the next
registration replays them. There is no Cancel, no Retry, no toast and no
finished entry.

## Alternatives rejected

- **A row bound to the request that opened the pane.** It was the first shape and
  `nocx-oalo1.8.2` removed it. The install outlives the request, so the row did
  too little for too short a time, and a reconnect lost it.
- **A Cancel RPC.** There is no safe stopping point: the remote write is the
  dangerous half, and the decision that would stop it belongs to mode and
  consent. Offering the press would promise something the product cannot do.
- **A finished row or a toast.** The connection's axis already reports the
  helper's availability; a second report would disagree with it the first time
  one arrived late.
- **A second queue or a per-row socket state in the transport.** The critical
  FIFO already exists and already refuses to lose a non-refreshable frame; the
  table plus that FIFO is the whole mechanism.

## Consequences

`operation.row` is on the window/coordinator protocol surface, so adding it moved
`ProtocolVersion` 51 → 52 and its golden. The catalogue stays the one owner of
the sentence (`internal.helper.install`'s `waiting`) and of `RowAlways`; the
composition root joins that sentence to the attempt farhelper owns. The next
background operation that wants a row inherits the shape: identity, revision,
kind, title, machine, stage, counters — and a stated answer to why it has no
Cancel, if it has none.
