# ADR-bdq2sbjy — A connected pane's second press opens a shell with blocks

- **Status:** Accepted (stage `nocx-oalo1.8`, task `nocx-oalo1.8.4`)
- **Date:** 2026-11-29
- **Related:** [ADR-ba6xet1b](ba6xet1b-a-connection-fact-has-one-owner.md) (the
  backend decides when an offer exists and the renderer only draws it),
  [ADR-727g63tr](727g63tr-the-far-helper-is-a-fact-of-the-connection-and-panels-reach-the-host-only-through-it.md)
  (the helper's axis, which introduced `helper.action` as the shape of a second offer),
  design §5.2 (the open order) and §5.8 (what a person sees),
  `contracts/pane.connection.schema.json`.

## Context

Design §5.2 races two ways of opening a pane. Channel 1 is the integrated attempt; a
plain shell is shown when it has not proved itself by the end of a three-second pause.
The person's first keystroke decides what happens to the candidate behind the plain
shell: no byte and the swap is quiet, one byte and the design says, in its own words,
"the head says blocks are ready; a new shell only on request" (§5.2, and the same
sentence in §5.5's scenario at 25 s).

That press had no shape on the wire. `pane.connection` carries exactly one offer,
`reconnect: {endsShells}` (ADR-ba6xet1b, design §5.4/§5.8), and the schema's cross-field
rule said what a connected transport may offer: a **shell retry** and nothing else —
`shellFailure` required, `endsShells` const `0`. The renderer mirrors that rule in
`connection-store.ts`, so a shape outside it is dropped before any surface sees it. A
new shell over a proved integration is neither: the connection is healthy, and the press
ends the pane's own plain shell (`endsShells: 1`).

## Decision

**Admit one more offer on a healthy connection, named strictly by the open order's own
state.** `reconnect` on a `connected` transport is the shell retry when `shellFailure` is
present (`endsShells` must be `0`), and the open order's new shell when
`attempt {shown: "plain", candidate: "ready"}` is (then `endsShells` is at least `1`).
Nothing else is admitted, and the two are mutually exclusive because the first requires
`shellFailure` and the second forbids it.

**The press runs the pane's own open again.** It is `pane.reconnect` carrying the offer's
epoch, which the driver accepts for this state and carries out as `RequestReopen` — the
same action a refused shell's press takes: the pane's open run, on the transport that is
already working. The order that was holding the candidate ends with the press, so nothing
hidden outlives the layout that would have shown it.

**The renderer decides nothing.** The head draws the button because the offer is present
and calls it "Switch to blocks" from the attempt the same observation carries; the press
is the one door the renderer has for a shell on a connection (ADR-ba6xet1b).

## Alternatives rejected

- **A new RPC, `pane.switchToBlocks`.** It would be a second owner of "open a shell for
  this pane" (AD-8) for a shape the existing offer already expresses: which shell a press
  opens and what ends with it. A wire method is a permanent surface; the state that
  justifies it is one member of an object that already exists.
- **Promoting the held candidate into the pane instead of opening a new shell.** It is
  what the order's own comment of `nocx-oalo1.8.3` anticipates ("it is what an explicit
  switch would move the pane onto"), and it would guarantee blocks on a host slow enough
  to have lost the race. It also needs a new press, a hand-over of a candidate between
  the order's watcher and the driver, and an adoption path that is not an open. The
  design's sentence asks for a NEW SHELL, and this task's scope is the renderer, so the
  press takes the path that exists. If the owner wants the guarantee rather than the
  sentence, the promote is a separate record and a separate task — filed, not implied.
- **Letting the renderer open a second pane on the same profile.** The person would end
  up with two tabs and the connection's plain shell still running; "blocks are ready"
  would be true of a different pane than the one showing it.

## Consequences

- A healthy connection can now offer one press that is not a shell retry. Every surface
  that reads `reconnect` keeps working: the count is what the press ends, and the head
  asks before it ends shells (`reconnectAsksFirst`), so the press is explicit.
- The new shell is an OPEN, so it races integration exactly as any open does: on a host
  that is slow enough to lose the pause twice, the press can land on another plain shell
  — and the head then says `plain`/`trying` or `ready` again, honestly. The alternative
  above is what would remove that, and it is a decision the owner can still take.
- The order publishes `shown: integrated` when the new shell becomes the pane's, and the
  renderer rebinds onto it through the same quiet-swap path the backend's own swap uses
  (`_bindSession('rebind')`), so a press and a swap are one adoption, not two.
