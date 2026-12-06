# The authenticated lifecycle protocol

- **Status:** Implemented (kernel model) / normative for adapters and consumers
- **Date:** 2026-08-08
- **Implements:** [ADR-0024](decisions/0024-authenticated-shell-integration-channel.md),
  decisions 2, 3, 5, 6, 7 and 8. Read the ADR first; this document is the wire
  contract it leaves open, plus the state model the kernel enforces.
- **Epic / bead:** `nocx-u7uh` / `nocx-u7uh.2` (the protocol kernel)
- **Reference implementation:** `internal/lifecycle` (Go, pure model — no
  transport, no shell code). The kernel is the normative state machine; a
  conformance test that disagrees with this document is a bug in one of them.

This document specifies the authenticated channel over which a shell reports its
command lifecycle, and the kernel model that consumes it. A shell adapter author
and a frontend author can both work from this document alone.

## 1. Vocabulary

| Term           | Meaning                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| -------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Transport**  | The channel that carries envelopes. Local: a descriptor handed over at spawn. Remote: a loopback TCP port obtained from the remote sshd — a `forward` op on THIS MACHINE'S HELPER (`internal/helper/tunnelchan` over the helper's ssh service, nocx-50w7p.8; it was `ssh.TunnelConn.Listen` in the coordinator's own client before the dial moved) — connected by the shell's bootstrap. One transport may carry several domains; several transports may feed one lane. |
| **Lane**       | One input-routing lane (one terminal tab). At most one **active** domain per lane. A lane holds a stack of domains; the top of the stack is the active one.                                                                                                                                                                                                                                                                                                             |
| **Domain**     | One authenticated shell or helper instance. Logical — never an alias for a transport. Carries an id, an epoch and an optional parent.                                                                                                                                                                                                                                                                                                                                   |
| **Epoch**      | The generation of a domain instance. Monotonic per kernel instance, assigned at creation, never reused, never resumed: a new establishment is a new domain with a new epoch.                                                                                                                                                                                                                                                                                            |
| **Capability** | The per-epoch authenticator: at least 256 random bits, minted by the kernel, delivered to the shell by one of the two carriers ADR-0049 left standing (§4), never passed as an environment variable, never derived from the transport, and carried on the INBOUND half of the channel only (§2).                                                                                                                                                                        |
| **Attempt**    | One command execution. Belongs to exactly one domain; cannot cross an activation boundary.                                                                                                                                                                                                                                                                                                                                                                              |
| **Lifecycle**  | The per-lane authority axis: `Native                                                                                                                                                                                                                                                                                                                                                                                                                                    | PromptReady(domain) | Running(attempt) | Desynchronized(domain) | Lost` (ADR-0024 decision 6). |

## 2. The envelope

Every event travels in an envelope. **Every** envelope carries the full addressing
tuple — protocol version, lane id, domain id, epoch and monotonic sequence — and
every INBOUND envelope also carries the bearer capability. No API anywhere obtains
lane, domain or epoch from a singleton; they are addressed explicitly in every
message. This is the property that keeps the remote helper a third adapter instead
of a protocol rewrite.

```
+--------+--------+--------+--------+------------------+
| length |  v:1   |  lane  |  dom   |  epoch (u64)     |
+--------+--------+--------+--------+------------------+
|  seq (u64)      |  cap (32 bytes)*  |  event payload  |
+-----------------+-------------------+-----------------+
                     * inbound only
```

Wire encoding: **JSON** (UTF-8), length-delimited by a 4-byte big-endian length
prefix preceding the JSON bytes. The envelope fields:

| Field      | JSON    | Type                   | Rule                                                                                              |
| ---------- | ------- | ---------------------- | ------------------------------------------------------------------------------------------------- |
| Version    | `v`     | integer                | `1` today. Anything else is rejected before any state is consulted.                               |
| Lane       | `lane`  | string                 | The lane the event addresses. Must equal the addressed domain's lane.                             |
| Domain     | `dom`   | string                 | The domain instance. Must exist and be bound to the transport the frame arrived on.               |
| Epoch      | `epoch` | integer                | Must equal the domain's live epoch.                                                               |
| Sequence   | `seq`   | integer                | Strictly increasing per domain within its epoch. See §11.                                         |
| Capability | `cap`   | 64 lowercase hex chars | The bearer. Authenticates the frame. **Inbound only** — absent from every outbound frame. See §4. |
| Event      | `evt`   | string                 | The event kind, §6.                                                                               |

Outbound envelopes (kernel → shell: `accept`, `refresh_request`, `domain_grant`,
`agent_enrolled`, `agent_withdrawn`) use the same envelope shape, **minus the
`cap` field, which they omit entirely**. The direction is not symmetric and must
not be made so:

- The kernel is the only sender on the outbound half, and the shell already holds
  the capability its bootstrap gave it, so an echoed bearer authenticates nobody
  to anybody. It cannot even authenticate the peer to the shell: the shell's own
  `hello` hands that peer the capability one frame earlier.
- The outbound half is the direction an actor the transport does not stop can
  read. The local carrier is a socketpair whose child end is handed over with
  `exec.Cmd.ExtraFiles` (which clears `FD_CLOEXEC`) and whose number is exported
  as `NOCX_LIFECYCLE_FD`, so every descendant of the shell holds a reader on it
  for the shell's whole life — and that descendant is precisely the actor ADR-0024
  names when it makes the capability mandatory rather than belt-and-braces.

A shell identifies an inbound-to-it frame by `dom` and `epoch`, which are names
rather than secrets and are already in its environment. The kernel, receiving a
frame with no `cap`, refuses it: an absent capability decodes to the zero value,
and a zero capability authenticates nobody (`internal/lifecycle`'s explicit zero
test). Recorded 2026-09-03 (`nocx-aqz7o`), when every outbound frame carried the
capability in cleartext and the property above did not hold by construction.

**What this does not cover.** A `domain_grant`'s `bootstrap` is opaque text the
parent executes, and for a local nested environment that text is the child's
rcfile, containing the CHILD's capability. It travels the same descriptor. That
is inherent to the shape of §9 — the parent has to receive something to hand its
child — and it is a separate question with a separate answer.

## 3. Event kinds

| Kind                 | Direction       | Payload                                                                  | Meaning                                                                            |
| -------------------- | --------------- | ------------------------------------------------------------------------ | ---------------------------------------------------------------------------------- |
| `hello`              | shell → kernel  | `shell` (kind), `max_frame` (optional)                                   | First frame of a connection. Establishes the domain (§5).                          |
| `accept`             | kernel → shell  | —                                                                        | The domain is live; the shell may suppress its prompt and emit lifecycle events.   |
| `start`              | shell → kernel  | `attempt` (optional), `command`                                          | A command began. §7.                                                               |
| `complete`           | shell → kernel  | `attempt`, `exit_code` (optional), `fence`                               | A command ended. §8.                                                               |
| `prompt_ready`       | shell → kernel  | —                                                                        | The shell is at a prompt; the editor may own keys.                                 |
| `refresh_request`    | kernel → shell  | `request`                                                                | nocx demands an authenticated state snapshot. §10.                                 |
| `snapshot`           | shell → kernel  | `request`, `shell_state`, `active_attempt`, `last_completed`, `next_seq` | The shell's authoritative state. §10.                                              |
| `domain_established` | kernel → (fact) | —                                                                        | Published when the handshake completes; the frontend keys enhanced mode on it.     |
| `domain_suspended`   | shell → kernel  | —                                                                        | The shell is entering a nested environment; its domain yields the lane.            |
| `domain_activated`   | shell → kernel  | —                                                                        | The shell is back; its domain reclaims the lane.                                   |
| `domain_closed`      | shell → kernel  | —                                                                        | The shell instance is ending.                                                      |
| `domain_request`     | shell → kernel  | `request`, `env`, `host`/`user`/`port` (ssh)                             | The parent asks for a child domain for a nested environment it is entering. §9.    |
| `domain_grant`       | kernel → shell  | `request`, `domain`, `epoch`, `bootstrap`                                | The answer: the child's identity and the opaque bootstrap the parent executes. §9. |
| `agent_enrol`        | shell → kernel  | `request`, `agent`, `cols`, `rows`                                       | The pane is about to run an agent; keep its screen. §15.                           |
| `agent_enrolled`     | kernel → shell  | `request`, `agent`, `enrolled`, `pending`, `reason`                      | The verdict, a wait on a question, or that question closing. §15.4.                |
| `agent_withdraw`     | shell → kernel  | `request`                                                                | The agent has returned; the interval closes. §15.                                  |
| `agent_withdrawn`    | kernel → shell  | `request`                                                                | The close is acknowledged. §15.                                                    |

**Two kinds have left this protocol**: `agent_report` and `agent_reported`, the
declaration and its answer. §16 is superseded; read that section's own notice.

`accept`, `refresh_request`, `domain_grant`, `agent_enrolled` and
`agent_withdrawn` are kernel-originated; ingesting them from a shell is a
protocol violation. Everything else is shell-originated.

## 4. Authentication

**Property (ADR-0024 decision 2):** possession of the transport is not possession
of the domain. An inherited descriptor, a discovered listening address, or a mere
connection must never let a descendant or another local user publish an event.
Every INBOUND envelope therefore carries the domain's per-epoch **bearer
capability**, and the kernel verifies it **before any domain or sequence state is
consulted or mutated** (decision 7). The outbound direction carries none, and it
is that asymmetry — not the bearer alone — that makes the property hold: a
capability written back onto a descriptor the descendant inherits is a capability
the descendant can read (§2). A frame with a wrong capability is rejected as if it never
arrived: no state read, no counter advance, and the failure counts toward the
handshake rate limit (§5).

**Why bearer, not MAC.** The threat model's transport reachability varies — a
descendant holds the local descriptor; any local user on the remote host can open
the forwarded port — but every party that can observe frames on the transport is
in the same trust class as one that could read a shared key out of the same
process or socket memory, so a MAC adds an assumption (a key the shell can compute
with, i.e. a helper binary) without adding a boundary. What a MAC would defend —
an attacker who can read frames but not the key — does not exist in the ADR's
stated threat model, and bearer is implementable by the shells we support today
(bash network redirection, no crypto). The capability is 256 random bits, per
epoch, never exported, never in the environment, and replay-safe within its epoch
via the sequence rule (§11); authority rotates with the epoch, and a new epoch is a
new capability.

The capability never enters an argv word, an environment variable or a filesystem
NAME, and the kernel keeps it only in memory on the domain record. There are
exactly two carriers by which it reaches a shell, and
`internal/shellintegration/capability_source.go` owns both:

- the shell reads it once from an **inherited, already-unlinked descriptor** and
  closes that descriptor — the remote tiers, whose rcfile is an installed
  generation file published long before the session and therefore capability-free
  by construction;
- the value is written into the **text of an rcfile that is itself delivered
  through a descriptor** (`/dev/fd/N`) — the local nested child, where the
  bootstrap IS the rcfile and never becomes a filesystem object.

**Amended 2026-08-20 (ADR-0049).** This paragraph used to say the capability was
substituted into the integration script text at install time (`@CAP@`), which was
true of a carrier that is gone: that text travelled inside the remote SSH command,
so the bearer reached the far host's process arguments and every recorder of the
exec request. The substitution point is `@CAPSRC@` now, and what goes in it is one
of the two forms above.

## 5. Establishment: the handshake

A listener existing is not a channel being live (decision 3). The sequence:

1. nocx establishes the transport (local: descriptor handed over at spawn;
   remote: the helper's `ssh.forward`). Refusal — `AllowTcpForwarding off`, or a bind
   outside `PermitListen` — ends here, in conventional mode.
2. nocx mints the domain (id, epoch, capability) and the shell's bootstrap embeds
   the capability.
3. The shell connects and sends `hello` (sequence 1, bearer = capability).
4. nocx validates version, domain, epoch, capability, lane legality and parent
   state, and answers `accept` — flushed to the transport on the backend's own
   authority, as soon as it is minted (ADR-0062). Nothing external gates this
   step: not a renderer, not a subscriber, not an acknowledgement of any kind.
5. **Only after `accept`** may the shell suppress its prompt or emit lifecycle
   events. The kernel enforces this: lifecycle events for a domain that is not
   `Established` are rejected. Enhanced mode is entered only after the frontend
   has the published `domain_established` fact.
6. Timeout (`hello_timeout`, 10 s) or any failure leaves the visible native
   prompt in place.

**Step 5 is two separate conditions, and only one of them ever needed a wire
round trip.** The shell's prompt-suppression authority and the frontend's
enhanced mode are gated independently: the kernel enforces the first on its
own read model (`requireActive` refusing `ErrDomainPending` while the domain
is `acceptPending`), and the second is a fact about what the frontend has
received, which the frontend already knows without telling the backend.
Until 2026-09-10 the backend nonetheless withheld the accept itself until a
renderer sent `lifecycle.establishAck` — a mechanism, not part of this
document's normative shape, recorded in ADR-0024 decision 9's history and
retired by [ADR-0062](decisions/0062-the-backend-flushes-the-accept-on-its-own-authority.md).
It collapsed the two conditions into one: an accept-producing hello opened
an establishment episode and the accept sat unflushed until an
acknowledgement for that exact generation arrived, which meant a session
with no subscriber — a pane `WSServer.OpenSession` opens on the backend's
own initiative, which creates no ring and no subscriber by design — could
never be acknowledged and therefore could never establish. ADR-0062 removed
the wait; step 4 above is what replaced it, and step 5's kernel-side gate is
unchanged by the removal — read ADR-0062 before touching either.

`accept`, `refresh_request`, `domain_grant`, `agent_enrolled` and
`agent_withdrawn` are kernel-originated; ingesting them from a shell is a
protocol violation. Everything else is shell-originated. **Three outbound kinds, one boundary:** the transport port
carries exactly three kinds of envelope — `accept`, `refresh_request` and
`domain_grant`, the replies the shell must see. `domain_established` (and
every other fact about domain and attempt state) is **not** a transport
envelope: it is a published fact for the frontend projection layer, derived
from the kernel's read model by the publication bead
(`nocx-u7uh.5`/`.13`). Adapters implement the port and see only the three
reply kinds; projection authors consume the read model. There is no fourth
path.

**The first authenticated connection claims the epoch.** A `hello` for an
already-`Established` domain with a matching capability is a _reconnect_: it is
accepted (a fresh `accept` is answered) and the sequence counter is **not** reset
(§11). A `hello` with a wrong capability for a live domain is a rejected
candidate: it can neither mutate nor preempt.

**Bounds.** Failed handshakes are rate-limited per lane: 8 failures per 30 s
window; beyond that, new establishment requests on that lane are refused until the
window drains. Connection count and handshake time are bounded at the transport
adapter (the same numbers the kernel enforces for frames: `hello` ≤ 1 KiB, frame ≤
256 KiB, handshake ≤ 10 s).

## 6. Frames and budgets

- **Framing:** 4-byte big-endian length prefix, then the JSON bytes. Length is
  the JSON byte count. Frames are size-bounded: **max_frame = 256 KiB**; `hello` is
  additionally bounded to **1 KiB**.
- **Desynchronization** (decision 7): a framing gap or corruption does not revoke
  the epoch — every ordinary program would be a one-write kill switch. The domain
  enters `Desynchronized` and the lane's lifecycle becomes `Desynchronized(domain)`.
- **Budgets, per desync episode, concrete:**
  - `scan_bytes` = **64 KiB** of garbage scanned by the adapter,
  - `scan_frames` = **128** garbage frames,
  - `scan_duration` = **30 s** since the episode began,
  - `max_desync_episodes` = **3** per domain lifetime.
- Exhausting any budget **revokes the domain**: it is closed, its open attempts
  become `unknown`, and the lane falls to `Native`. Availability against a
  descendant that continuously writes to the transport is not guaranteed and
  cannot be; integrity and safe recovery are (ADR-0024 decision 10).

The adapter scans forward for the next frame boundary within `scan_bytes`; every
garbage region it skips is reported to the kernel so the budget can be enforced in
one place. A validly-framed, authenticated envelope found by scanning is delivered
to the kernel, which quarantines it (rejects it, mutating nothing) while the
domain is `Desynchronized` — framing recovery is not state recovery.

## 7. Attempts: start

An attempt is open from submit or authenticated `start` until an authenticated
same-domain `complete` (decision 5). At most one attempt is open per domain at a
time.

**App-originated (submit).** The editor submit synchronously creates the attempt
— id, app-owned command text, cwd, host, start time — **before** the bytes that
could cause the shell's own `start` are written to the pty. The lane moves to
`Running(attempt)`.

An assistant submission may withdraw its reservation with
`lifecycle.abandonAttempt` on the original authenticated renderer binding. The
renderer can make this claim only before queueing the first input intent. It
uses the coordinator's attempt ID even if cancellation preceded the submit
reply. Withdrawal closes that attempt as unknown, without an exit or a signal.
The lane can return to an already confirmed prompt if its reservation still
holds that prompt and no intervening input or lifecycle fact invalidated it.
Otherwise admission waits for an authenticated shell fact.

**Input admission and the fence.** A renderer's input is admitted against the
lane's confirmed prompt, and the transport opens a fence around the handoff
(`beginSessionInput` → `Kernel.BeginInput`): the lane counts the write as
unresolved until the answer to one question arrives — could this write have
reached the shell. A write that may have landed (`executed` with bytes written,
`failed_partial`, `delivery_unknown`, `in_progress`, or any failure of the
intent call itself, including a cancelled context) invalidates the confirmed
prompt. A refusal or a final `executed` or `cancelled` receipt with zero bytes
written preserves that confirmation. The uncertain answer
is deliberately the invalidating one: `CommitBy` is checked before the payload
reaches the writer, so a write already begun can land after the deadline, and no
proof of absence is available. The lane then recovers by itself — the next
authenticated `prompt_ready` that finds no fence open confirms the prompt again —
which is why the fence is released on every branch rather than only on a
conclusive verdict: a fence left open never reopens admission, and every later
withdrawal then waits for a shell fact that cannot arrive.

For an authorized assistant submission, the coordinator opens the reservation
while the broker request and its original attachment can still authorize it.
If withdrawal won, a queued submit receives a refusal before opening an
attempt. The original renderer can withdraw an admitted attempt by its
`submitId`-matched lifecycle fact even if the submit reply did not arrive.

A successful Enter receipt can preserve a newer authenticated prompt when the
assistant's sequential Paste and Enter account for the input and the same
attempt reported Start, Complete, and a fresh prompt before the receipt. A
new assistant reservation waits for that receipt. An intervening input or
binding change breaks the chain. An uncertain receipt still invalidates the
prompt and requires another authenticated prompt fact.

**Which input paths the fence covers.** It covers the renderer's input paths
that reach the transport: raw data frames, `session.intent`, and the Stop path
that writes the interrupt byte. Two app-side writers do not pass through it, and
are named here rather than half-guarded with a second seam:
`internal/app/panetyping.go` (`paneInput.Accept` → `EnqueueWrite`) and
`internal/app/session_keys.go` (`session.keys` → helper `Intent`). Each writes
into a pane from inside the app, where there is no connection-scoped lane to
fence; what they can race is the window that already exists between an
authenticated `prompt_ready` and the first byte, not the withdrawal above, which
is a renderer claim about a submission it has not queued.

**Shell-originated (start).** Both origins are legitimate, because an
authenticated `start` is exactly as attributable as an authenticated `complete`:

- `start` with an explicit `attempt` that matches the single pending app attempt
  → **attaches**; the attempt keeps its id, command text, cwd, host and secret
  representation. The shell's `command` field is ignored outright (privacy rule:
  the wire line may carry vault-resolved secrets while the app's text carries
  references).
- `start` without an `attempt` and a pending app attempt in the same domain →
  attaches to it.
- `start` with an explicit `attempt` that matches nothing → creates a
  shell-originated attempt with that id.
- `start` with an explicit `attempt` that **mismatches** a pending app attempt →
  rejected (a second top-level attempt over a pending one is never silent).
- `start` while an attempt already runs in the domain → rejected: a nested event
  or a protocol violation, never a second top-level attempt.

A `start` is legal at lane lifecycle `PromptReady(domain)`, or attaches to the
domain's open, unstarted app attempt. The domain must be active and `Established`.

## 8. Attempts: completion, the fence

`complete` carries an **optional** attempt id, an optional exit code, and the
**fence**: 32
random bytes (64 hex chars) the shell generated when the command finished and also
writes to the pty **after** the command's output. The fence is a rendezvous for
render ordering — the visual freeze waits for both the authenticated completion
and the matching fence bytes in render order — and carries **no authority**: a
fence with no authenticated event behind it does nothing at all (decision 1
carve-out). The kernel requires the fence to be present (non-zero); the shell's
script must write exactly the same bytes to the terminal.

**Why the id is optional, and it is not a convenience.** A shell that attaches to
an attempt the editor submitted never learns the app-minted id — `start` attaches
precisely by _not_ naming one, and there is no outbound envelope that would tell
it (§3 allows exactly two, `accept` and `refresh_request`). A required id here
made completion unreachable from the shell on the primary path. So the id is
omitted and the kernel resolves the domain's single open attempt by context,
which is unambiguous because the kernel permits at most one open attempt per
domain. When an id **is** present it must be that attempt; a foreign or unknown
id is still rejected, so optionality did not loosen the cross-attempt rule.
Found by implementing the shell side against this document, which is what that
implementation is for.

Validation: the attempt must exist, be open, and belong to the **active** domain
— a completion for a suspended, closed or lost domain, or for another domain, is
rejected ("an attempt cannot complete across domains"). The exit status is set
exactly once: a second `complete` for the same attempt is rejected.

**Readiness is not completion.** An authenticated `prompt_ready` may arrive while
an app attempt is open but has not started. The kernel makes input ready and
primes that attempt; the renderer must restore the editor without completing or
abandoning its record. A delayed genuine `start` still attaches to the same submit.
When a valid fact then names a different attempt in that domain, the invariant
of one open attempt per domain proves the retained record can no longer be open.
Without a completion fact for it, the renderer settles it `unknown` before projecting the
new attempt, so a cancelled input cannot keep a Running badge or acquire a fake
exit status.
This includes Fish's native `fish_cancel`: cancelling a parser continuation
repaints its cached prompt without a `fish_prompt` event, so the adapter publishes
one ready observation, never a fabricated execution.

**Abandonment.** Nothing may mark an attempt successful and nothing may assign it
an exit code it did not report (decision 5). An open attempt becomes `unknown`
only on: transport loss of its domain, closure of its domain, an authenticated
snapshot that cannot recover its completion, or an explicit abandon (native-mode
escape). An unstarted, primed app attempt also becomes `unknown` on a second
genuine prompt observation or a fresh submit, if no start attached between them.
The first ready observation alone does not settle it. Absence of a completion is
not a timeout — commands legitimately run for hours.

## 9. Domains: the stack

A lane holds a stack of domains, bottom (oldest) to top (newest); the top is the
**active** domain when its state is `Established`. States:

| State            | Meaning                                                                 |
| ---------------- | ----------------------------------------------------------------------- |
| `Pending`        | Minted; awaiting authenticated `hello`. No lifecycle events accepted.   |
| `Established`    | Past `accept`. The only state that can be active.                       |
| `Suspended`      | Yielded the lane to a child; not active. Events rejected.               |
| `Desynchronized` | Auth held, authority suspended pending an authenticated snapshot (§10). |
| `Closed`         | Ended cleanly (`domain_closed`) or revoked (budget exhaustion).         |
| `Lost`           | Its transport died, or its parent chain was lost.                       |

Transitions are authenticated events, never frontend stack guessing (decision 2):

- **`domain_suspended`** — the active domain yields. It stays in the stack; the
  lane has no active domain until a child establishes or the parent is
  re-activated. If an attempt is open in the suspending domain it stays open,
  suspended with it.
- **Establishment of a child** (parent's `hello` accepted) — requires the parent
  to be `Suspended` (a child established over an active parent is rejected: the
  adapter must suspend first) and requires the parent to be the top of the stack
  (the chain is linear — one child at a time). The child is pushed and becomes
  active.
- **`domain_activated`** — the top-of-stack suspended domain reclaims the lane. If
  it has an open attempt the lane goes `Running(attempt)`, else `PromptReady`.
  Activation is the _only_ way a suspended domain returns. An activation may
  also arrive while a child of the activating domain is still on the stack —
  the child's interactive session ended with its process, and the child's own
  end reaches the kernel by another channel (a forwarded transport's EOF) or
  not at all (a far shell with no exit-time goodbye), so the authenticated
  activation supersedes those descendants: they are removed, their open
  attempts become `unknown`, and the parent reclaims the lane in the same
  frame (nocx-1ebrs.39). A stack entry the activator does not own is still
  refused.
- **`domain_closed`** — the top-of-stack domain ends. It is removed; its open
  attempts become `unknown`; the lane has no active domain (a suspended parent
  below does **not** auto-activate — it needs its own authenticated activation).
- A **top-level** domain (no parent) requires the lane to have no live domains;
  one root per lane at a time.

**Nesting is a request/grant, and the stream is owned one domain at a
time.** The parent shell detects the nested command (sudo/su/ssh) in its
preexec hook, sends `domain_request` (`env` names the environment; `host`,
`user`, `port` carry the ssh destination), and blocks reading the channel.
The kernel validates the request (parent active and top-of-stack; known env
kind; ssh requires a host) and answers `domain_grant` — addressed to the
PARENT's connection — carrying the request echo plus, once the publisher's
grant seam has minted the child (`kernel.RequestDomain`, the kernel stays the
sole minter) and composed it, the child's domain id, epoch and an **opaque,
already-substituted bootstrap** the parent executes verbatim. The bootstrap
is opaque text: the parent never parses it, the per-epoch capability rides
inside it (never in the environment), and an **empty bootstrap is the
refusal** — the parent runs its command conventionally, never suspended
under a child that cannot exist (forwarding refused, sudo policy, an
unsupported shell).

The stream-ownership interval, both ends named (the descriptor-handoff
invariant the adapters must not break):

> The **parent** owns the channel stream from its `hello` until it has read
> the grant for its request. It then sends `domain_suspended` (a child's
> `hello` requires the parent Suspended — never exec the child before that
> frame is written) and execs the child with the bootstrap. The **child**
> owns the stream from its exec until the child process exits. The parent
> resumes at its next prompt boundary and sends `domain_activated`; only
> that authenticated activation restores it — a close alone must not.

And the failure interval, which is the one that bites:

> The child never establishes (bootstrap refused, sudo policy, no
> forwarding). The parent still resumes at its next prompt boundary and
> still activates — the kernel accepts an activation of a parent whose
> child never established (a Pending child is not on the stack), and a late
> frame from that stillborn child is rejected against the restored parent.

Delivery of the bootstrap is per environment: for **sudo/su** (same
machine) the parent stages it and the child reads it through a **preserved
descriptor** (`sudo --preserve-fds=N … --rcfile /dev/fd/N`); the per-epoch
capability never enters a filesystem object (ADR-0024's own preference,
recorded in its open-questions section). For **ssh** the bootstrap is a
**rewritten command line** the parent executes — ADR-0022: the ssh command
line is the carrier — carrying the child's forwarded lifecycle port as a
reverse forward on that same ssh connection plus the in-band install
payload. Where the local platform cannot preserve the descriptor (sudo
policy, su that closes fds), the honest fallback is the conventional
terminal, visible in the product. `docker exec` is conventional-only by
owner decision: neither an inherited descriptor nor a loopback port crosses
the container boundary — that is a container transport of its own.
Events from a suspended, closed or lost domain are rejected against the active
lane — stale events can never touch the live domain.

## 10. Desynchronization and the snapshot

**Entry.** The adapter reports a framing gap (`notify_gap` with the scanned
garbage bytes/frames). The domain becomes `Desynchronized`; if it was active the
lane lifecycle becomes `Desynchronized(domain)` — editor ownership is revoked,
input routes raw, the terminal stays visible, and ordinary lifecycle events are
quarantined (rejected, nothing mutated). The kernel emits `refresh_request` with a
fresh request id, and the adapter restores a visible prompt immediately (decision
9: a `Desynchronized` domain is not live; waiting for "the next prompt" at a
suppressed prompt would produce an invisible prompt taking raw input).

**Exit — only a snapshot answering nocx's own refresh request restores authority**
(decision 7). `snapshot` carries:

- `request` — must equal the outstanding refresh request id; otherwise rejected.
- `shell_state` — `at_prompt` | `running`.
- `active_attempt` — the attempt the shell believes is running, if any.
- `last_completed` — the last completed attempt and its exit code, if any.
- `next_seq` — the shell's next sequence number; must be strictly greater than the
  kernel's last accepted sequence for the domain.

Reconciliation (never inventing success):

- an open attempt of the domain that the snapshot does not name as active and does
  not report completed → `unknown`;
- an open attempt named as `last_completed` → completed with the reported code;
- an `active_attempt` not currently open → a shell-originated attempt is created
  open with that id (the `start` was lost in the gap);
- the domain's expected sequence becomes `next_seq`; the domain returns to
  `Established`; the lane returns to `Running(active_attempt)` or `PromptReady`.

The budget (§6) bounds how long authority can stay revoked; exhaustion revokes the
domain. Repeated desync episodes are themselves budgeted (3 per domain lifetime).

## 11. Sequence and replay

- The counter is **per domain within its epoch**; the shell increments it on every
  envelope it sends.
- After authentication (version, domain, epoch, capability all valid), the kernel
  rejects duplicate or decreasing sequences (`seq <= last_accepted`). Gaps are
  permitted (strictly increasing, not consecutive).
- Sequence state mutates **only after** authentication: a wrong-capability frame
  with a high sequence advances nothing.
- A reconnect never resets the counter within an epoch; a new epoch means a new
  capability and a reset counter (fresh domain, fresh counter from 0).

## 12. Loss

Two losses, two code paths (decision 8):

- **Transport loss** (`transport_lost`) ends every domain bound to that transport:
  domain → `Lost`, capability and listener end with it, open attempts → `unknown`,
  and any lane whose active domain died falls to `Lost`. The cascade: a domain
  whose parent chain contains a lost domain is lost too (a child cannot outlive
  the parent it nests in). A new session gets a fresh epoch — never a resumed one.
- **Frontend/backend reconnect** is the publication layer's concern: it must
  either resume the existing domain or report ambiguity and revoke it. The kernel
  model does not reset on it.

In one local transition nocx revokes ownership, exposes the terminal, marks open
attempts `unknown`, and stops accepting events for the dead domain.

### 12.1 Restoration: the composite acknowledgement

This section is the home of the mechanism ADR-0024 decision 8 deliberately left open (`nocx-u7uh.20`). Its renderer-facing contract is amended by [ADR-0081](decisions/0081-recovery-and-prompt-boundaries-are-backend-owned-non-authoritative-effects.md): the backend retains the shell nonce, while the renderer sees a separate recovery episode ID and a typed sighting. ADR-0024's authority rules remain unchanged.

Decision 8 distinguishes two losses, and the **session coordinator** (the transport, not the kernel) tells them apart by two independent signals:

- the lifecycle adapter dies while the session channel's `Done()` is still open → **restoration is pending**; the sequence below runs;
- the pty/SSH channel `Done()` closes → the session is dead: emit `exit`, cancel any pending restoration, reject late acknowledgements, report a disconnected terminal, and make **no restoration claim**. If the two race, session death wins.

The kernel never distinguishes the two and never tries: on either signal the domain is `Lost` and the lane falls to `Lost` — the atomic local transition of decision 8 — and a new establishment is a fresh epoch.

**Restoring the user's visible prompt is a protocol action, and it can only be promised while the shell is reachable.** Over a dead connection the promise is not made. Over a live one the sequence is:

1. The channel dies, the pty lives. The lane is `Lost` (authority revoked at that instant) and the session enters **RecoveryPending**. The backend creates a new, non-secret `episodeId` for this exact live recovery episode.
2. The renderer applies the conventional presentation: native input, live region released, block model off, editor withdrawn — and offers no editor anywhere inside the span.
3. At the next prompt boundary the shell notices its send failed, clears its active latch, restores the native `PS1`, and writes the one-shot recovery marker to the pty immediately after the prompt. The recovery marker precedes the shell's separate OSC 133 B prompt-boundary marker in byte order.
4. The backend's session emulator recognizes the recovery marker using the private nonce retained for this episode. It emits a distinct internal recovery-sighting effect — never `EffectFence` — and the backend records `sighted` for the matching current episode. A separate `session.effect` kind `recovery` carries only the non-secret `episodeId`, with the normal session generation and effect ID as delivery identities. It carries no nonce or marker bytes.
5. `lifecycle.changed.recovery` publishes only `{episodeId, state}`; it never publishes the shell nonce as `fence` or `generation`. The episode state is the reconnect-safe record: a current-state resync returns the active episode and whether it is `sighted`, even if the at-most-once effect was dropped. The renderer does not inspect the grid or infer from silence.
6. Only after the renderer has both the current episode's `sighted` state and the conventional presentation applied does it acknowledge. `lifecycle.recoverAck` carries only session identity and `episodeId`. The backend accepts it only for that exact live episode and only after the backend matched the marker; it permits only `Lost → Native`.
7. The domain stays permanently `Lost`; any future integration is a fresh epoch, never a resumption.

**The private nonce and public episode ID are different values.** Each domain mints a distinct one-shot recovery nonce (32 random bytes), provisioned to the shell through the authenticated bootstrap while the channel is alive. The backend retains the expected nonce privately and uses it only to match the marker to the active episode. The nonce is never serialized in `lifecycle.changed`, `session.effect`, `lifecycle.recoverAck`, generated renderer types or product logs. The public `episodeId` is independently minted, scoped to the session incarnation, not derived from the nonce, and is not an authenticator. The recovery effect's generation and effect ID identify delivery only; they are not the recovery episode or authority.

The two effects are distinct. The recovery sighting locates the restoration; OSC 133 B is an untrusted prompt-boundary observation that may settle conventional-shell presentation and Ask screen handback. B does not prove shell identity, prompt ownership, lifecycle readiness, command completion or command status. The authenticated lifecycle channel remains the only lifecycle authority.

The recovery effect is at-most-once and never enters a replayable frame or output ring. A dropped effect cannot erase the durable `sighted` state, and a duplicate delivery is deduplicated by session generation and effect ID. The acknowledgement remains narrow and idempotent for the exact live episode: it cannot revive a `DomainLost`, grant ownership, open or complete an attempt, or move any state other than `Lost → Native`. Session exit cancels the episode, wins over a queued acknowledgement, and makes every late or stale acknowledgement fail.

### 12.2 Adoption: the coordinator dies, the domain does not

§12 above and §12.1 both describe a channel that BROKE. This one did not.

A helper-hosted session's lifecycle channel is a socketpair whose child end the
shell inherited at spawn and whose parent end the HELPER holds; the coordinator
reads the shell's frames as a relayed byte window. When the coordinator process
is replaced, nothing on the far side changes: the shell has its `accept`, its
descriptor is open, and it goes on emitting frames stamped with the domain,
epoch and capability it was given. What is gone is the registry that could place
them.

So the replacement **adopts** the domain (`Kernel.AdoptDomain`): it installs it
`Established` on the re-attached carrier with the identity the helper hands back
(`session.adopt-lifecycle`), and the lane goes to `PromptReady`. No `hello`, no
`accept`, no new epoch — there is no shell-side act to trigger one, and an epoch
exists to invalidate stale authority, which this is not.

This does not weaken §12's rule that a `Lost` domain stays `Lost`. That rule
binds a kernel that observed the loss and revoked authority; the adopting kernel
observed nothing, because it did not exist. **A domain may be adopted only by a
kernel that has never held it, and never after any kernel has marked it Lost** —
`AdoptDomain` refuses a domain id already in the registry, in any state.

Three properties keep adoption an authentication rather than a bypass:

- **The bearer is unchanged and still mandatory.** Every adopted frame is
  validated exactly as a minted domain's is. A descendant holding the descriptor
  gains nothing.
- **The stream resumes at the helper's lifecycle window HEAD.** The retained
  bytes below it are frames the previous coordinator already consumed, and they
  carry a capability the adopted domain still honours; replaying them would be
  replaying authenticated events.
- **The epoch counter is lifted past the adopted epoch**, so "never reused"
  holds across the two processes rather than only within one.

An attempt that was open when the coordinator was replaced is NOT adopted with
the domain: it belonged to the dead kernel, and its outcome comes back from the
replayed OSC 133 bytes, frontend-side (`nocx-k6p18.6`). The shell's `complete`
for it is rejected, the shell is never told, and its next `prompt_ready` is
accepted normally.

## 13. Security boundary

This protocol defends against hostile bytes on the terminal from any source
(ADR-0024 decision 10). It does **not** defend against a compromised shell or
shell plugin, a same-user process that can inspect the shell's memory or the
bootstrap, or a compromised backend. We authenticate who spoke; we can never prove
a compromised speaker told the truth.

## 14. The kernel (`internal/lifecycle`)

The kernel is the pure model: no transport, no shell, no `internal/pty` or
`internal/ssh` imports; testable with a fake transport. It exposes:

- `BindTransport(id, port)` — registers a transport; `port.Send` carries outbound
  envelopes (`accept`, `refresh_request`).
- `RequestDomain(lane, parent, transport)` → `{domain, epoch, capability}` — mints
  a `Pending` domain bound to the transport.
- `Ingest(transport, envelope)` — validates (version → domain → epoch →
  capability → sequence → legal transition) and applies; invalid events mutate
  nothing.
- `NotifyGap(transport, domain, bytes, frames)` — desync entry + budget
  accounting.
- `TransportLost(transport)` — §12.
- `SubmitAttempt(domain, command, cwd, host)` — app-originated attempt.
- `AbandonAttempt(id)` — explicit `unknown` (native-mode escape).
- `State(lane)`, `Attempt(id)`, registry lookups — read model for the publication
  layer; no current-domain singleton accessor exists anywhere.

The frontend receives published facts (a separate bead, `nocx-u7uh.13`/`.5`), not
raw frames and never a capability.

## 15. Agent enrolment: the interval a backend grid lives in

- **Implements:** the AD-6 amendment in [`architecture.md`](architecture.md) ("A live
  grid for an enrolled pane"), and D5/D13 of the orchestration mechanism design.
- **Bead:** `nocx-szb40.5`.

The backend may keep a live VT grid for a pane, so that what a pane is doing can be read
while no client is attached. The amendment permits it only inside an **interval**, and
says the interval opens by an **act** — a control-plane call naming a pane — and never by
an inference that a title or a command word looked like an agent, because an inferred set
has no upper bound and no audit. This is that act.

### 15.1 Why it is on this channel and not a socket of its own

The orchestration design's §7.1 says "requests enrolment over the private local socket",
which reads as a new transport. It is not one, and building one would be a mistake in two
separate ways. It would be a **second authenticator** for the same trust decision, next to
the one decision 2 already built and §13 already bounds. And it would not work: the
per-epoch capability is "substituted into the integration script text, never passed as an
environment variable" (§4), so a separate binary launched by the shell can inherit the
descriptor and cannot authenticate on it — possession of the transport is not possession
of the domain.

That is why the caller is a shell **function inside the integration bundle** rather than
the `nocx agent run` binary §7.1 describes. The binary's reason to exist is the rest of
§7.1 — staging an agent's config, and holding a pid a dispatcher enrolment can be pinned
to — and both belong to `nocx-dkawo`, which is about authority. A grid grants no
authority: it asks nocx to watch a pane the caller is already sitting in.

### 15.1.1 Launch configuration is resolved separately

The shell sends `agent_launch_resolve` before `agent_enrol`. It names the agent ID,
a request ID, and optional `pane_path` and `pane_cwd` resolution context. With context,
the record command resolves only against the pane's PATH and cwd, never the app's PATH.
An empty supplied PATH is not an omitted PATH. Failure refuses the launch with its reason;
there is no app-PATH fallback. An older shell that omits `pane_path` retains its existing
resolution behavior. Command, arguments and launch environment still come only from the
record. The digest, approval identity and launch payload all name the resolved absolute
executable. These additive fields are private to the authenticated shell/coordinator
channel, not the window/coordinator WebSocket or discovery surface. The coordinator
supplies its shell scripts, so those two ends move together.

The response's `local` field means that local agent-record resolution
applies to this invocation; it does not claim that the transport itself is local. The
backend sets it from the authenticated transport and its own worker-pane enrollment state,
never from a shell assertion. An ordinary local shell launch resolves the current
`agentrecord.Store` entry and gets an opaque ticket plus a versioned payload. A remote
launch or a server-classified `workers.spawn` pane gets `local:false`, no ticket and no
payload; `workers.spawn` therefore keeps its literal command and arguments. The payload
encodes the resolved executable followed by record arguments, then environment key/value
pairs.

`tool_surface` is a **second and independent** classification: it says this launch runs
where nocx's own MCP tool surface exists, which is a fact about the machine and not about
the record. The backend sets it true for every launch on a local transport and leaves it
absent otherwise, because a published generation on a host nobody here controls has no
helper and no socket of ours to point at. The two fields are separate because a
`workers.spawn` pane answers them differently — `local:false` with `tool_surface:true` —
and one field answering both is what left a spawned worker running with no nocx tools at
all (nocx-xn63t.6.49). `local` alone still decides whether a record's command, arguments
and environment are what runs; `tool_surface` alone decides whether the shell stages the
private `mcp.json` and appends `--mcp-config` to the literal command.

`non_launch_subcommands` is the record's own list — `update` for the shipped Claude
record — of first argument words that are not a launch (nocx-3an1s.1.3, GitHub #541).
`claude update` is the agent's maintenance command and rejects `--mcp-config` as an
unknown option, so the shell compares the person's first word against this list and, on a
match, runs the record's program with the typed argv only: no staged config, no
`--mcp-config`, and no enrolment, because a maintenance command is not an agent session.
It is a **space-joined string** rather than a JSON array because the shell consumers read
the frame without a JSON parser; the record validates every word to a spelling that cannot
contain a space. Only a local record answers it — a remote generation and a
`workers.spawn` literal have no record whose words could apply — and an older backend
leaves it absent, which is the empty list and therefore every invocation a launch.

Fields are hex data, not shell text. The publisher measures the fully JSON-encoded
`agent_launch_resolved` frame against `MaxFrameBytes`; an oversized response is refused and
its ticket is discarded.

`agent_enrol` remains the consent-and-observation act. It never carries command, arguments
or environment. A record-backed local request carries only the opaque ticket that binds it
to the resolved snapshot. Published bundles carry agent names only and contain no resolver
or payload decoder.

A ticket binds `(TransportID, LaneID, DomainID, Epoch, AgentID)` and its random token.
There is one live ticket per transport/lane/domain/epoch binding; a successful new resolve
supersedes the prior ticket for that binding, even when the agent ID differs. Tickets are
memory-only, have no wall-clock expiry while consent is pending, and are capped at 1024;
capacity refuses a new binding rather than evicting a live ticket. The first enrolment that
returns `pending` retains its ticket. Retries use that ticket with a fresh request ID. The
first final result consumes it. `agent_launch_cancel` is best-effort and has no reply; it
removes only a ticket matching the authenticated transport/lane/domain/epoch, agent ID and token.
Withdraw, domain suspension/close/revocation, epoch replacement, transport loss and app
shutdown also invalidate outstanding tickets.

### 15.2 The pair, and both ends of the interval

`agent_enrol` names what is about to run and the geometry to start at. It does **not**
name the pane: the pane is the envelope's lane, which the kernel authenticated, so a
caller cannot enrol a pane that is not its own.

The geometry comes from the shell rather than from the pty because at this point in the
backend nothing owns "how big is that pane" — no read model answers it — and inventing a
second owner of a pane's geometry to answer it once would be worse than taking the number
from the process that is about to _be_ that pane. It is a **starting value, not the
authority**: every subsequent window change reaches the grid from the pty's own path,
which is authoritative, so a wrong start is corrected by the first resize rather than
believed forever. Both dimensions are bounded (1..1000), because a grid is a real emulator
with a real allocation and the number arrives from a shell.

`agent_withdraw` closes the interval. It is the end the caller knows about — the agent it
bracketed has returned, however it returned. The backend closes the same interval again
when the session's output ends, which is the end that covers a caller that was killed
rather than one that returned. **Two ends, and neither is optimistic.**

The wrapper **brackets** the agent rather than `exec`ing it, which is where this differs
from §7.1's step 5. `exec` preserves a pid so a pin can survive it; that pin is what a
dispatcher needs and not what a grid needs, and bracketing buys the second end above.

### 15.3 The verdict is fail-closed on the wire, not merely in the code

`enrolled` is on the wire **only when it is true**. A refusal carries no such field at all.
That is deliberate and it is what makes the fail-closed rule structural rather than
careful: a truncated frame, a frame from an older backend, a frame half-composed by
something hostile — anything a reader does not positively recognise as consent is a
refusal, with no parsing that has to go right for the refusal to be reached.

The trap, which caught the first version of the test that asserts this: the **event kind
is itself `agent_enrolled`**, so a reader matching the bare word `enrolled` finds consent
in every refusal ever sent. Match the field — `"enrolled":true` — never the word.

An unwired backend refuses everything. This is the opposite of §9's grant, where an
unwired builder answers with an empty bootstrap and the parent runs its command
conventionally — right for an optional enhancement, wrong for something an invariant rests
on (D4: no enrolment, no orchestration).

### 15.4 What a refusal does, and what it does not do

The refusal is **printed in the pane**, with the backend's own sentence, because "the pane
says so" is not satisfied by a log line the person never reads — that is the silent-degrade
shape `AGENTS.md` names, where a feature that does not exist survives a release behind a
warning nobody sees. Every refusal the backend can produce is therefore a sentence, not a
code.

After a valid local record snapshot, a consent refusal or another final enrolment refusal
runs that invocation's cached executable, record arguments, environment and caller
arguments **without the tool surface**. It does not run the agent ID as a fallback. A
missing, disabled, unreadable or malformed local resolution has no valid launch snapshot,
so the local wrapper prints the refusal and starts nothing. A published remote wrapper is
different: it carries names only and runs the name conventionally on the remote host.

**A question is not a refusal** (`nocx-cyhfw`). The first start of an agent nobody has
answered for puts a question on screen — may this agent use nocx's tools — and that
question waits on a person, with no deadline, while the enrolment is a handshake the shell
bounds at seconds. The two waits cannot nest: holding the answer until a person clicked
meant nobody could click in time (`nocx-t7xds`), and refusing at once meant the shell
started the agent before anybody had answered. So the answer is a third shape:

1. `agent_enrolled` with `"pending":true` and a `reason` saying what is being asked, sent
   inside the handshake's bound. It never carries `enrolled`. The shell prints the sentence
   and **does not start the agent**.
2. The shell waits, outside the handshake, for a second `agent_enrolled` on the **same
   request**. That frame closes the question and carries neither `enrolled` nor `pending`,
   so nothing read after waiting can be consent. Every pane waiting on the same agent gets
   one, and the question is asked once however many wait.
3. If the closing frame has no `reason`, a person answered: the shell sends a fresh
   `agent_enrol` with the same launch ticket, which the stored answer settles like any
   other — enrolled after a yes, refused after a no. A final refusal prints its reason and
   runs the cached local record without tools; if the record itself was never resolved,
   the local wrapper starts nothing. If the closing frame has a `reason`, nobody could be
   asked or the answer could not be kept: the shell prints it and runs the cached local
   record without tools, and does not ask again.

Ctrl+C during the wait **cancels the launch**: the shell sends `agent_launch_cancel`, the
agent does not run and the command returns 130. The question stays on screen, and an answer
given later is still kept for the next start; its closing frame reaches a shell no longer
waiting for that request and is skipped like any other stale answer.

### 15.5 What enrolment may never decide

Enrolment is not lifecycle state. It may not open, complete or alter an execution attempt
(ADR-0024 decision 1), and the kernel keeps nothing about it — it authenticates the frame,
which is the one thing only it can do, and the fact then belongs to whoever owns grids. A
grid answers what is on the screen and where the cursor is, and nothing else; the two
decisions the amendment permits from one — may nocx type here, what does the indicator show
— are made by callers reading a frame, never by the grid and never here.

## 16. The participant's declaration — SUPERSEDED, and the mechanism is gone

> **SUPERSEDED 2026-09-18 by
> [ADR-0070](decisions/0070-a-worker-says-nocx-sees-the-coordinator-judges.md),
> recorded with the removal of `nocx-luqz9.6`.** Every mechanism this section
> described has been DELETED: the `agent_report` / `agent_reported` event pair and
> their kernel and codec arms, the drop (`NOCX_AGENT_REPORT`, a `mktemp` file the
> wrapper named to the agent and read after it exited), the declaration record and
> the outcome states it fed, and `workers.wait` — the tool whose whole purpose was
> to block on the verdict this section produced.
>
> **Why it stopped holding.** The design assumed an agent that exits when it is
> done. `workers.spawn` starts an interactive one, which ends its turn and waits —
> so the declaration never arrived while the worker lived, `workers.wait` held to
> its deadline (`nocx-9f1d4`), and the only party that could end the worker was the
> coordinator blocked in the wait.
>
> **What replaced it is on two other documents, and this section is not one of
> them.** A worker says what it has to say through the MCP tool `workers.report`
> (`{ kind, text }`, kinds `done` / `question` / `progress`), which travels on the
> tool endpoint under the pane's bearer — so it works from a remote host and needs
> no file. What a worker's SCREEN shows reaches its coordinator as an observation
> the pane observer produces, after it has held for a settle window, and carries no
> screen content. Both arrive in the coordinator's mailbox, which `workers.inbox`
> and `workers.holdings` read and the WAKE types one pointer line about
> (`internal/workers/wake.go`). **nocx records no outcome at all**: the record's
> states are `prepared`, `live`, `exited`, `closed` and `interrupted`, and the
> coordinator — which holds the words and saw the pane — judges what they mean.
>
> **The channel's role is untouched.** What §16 shared with §15 remains true of
> §15: the per-epoch capability on the authenticated channel is still how a pane
> proves which shell it is, and enrolment (`agent_enrol` / `agent_withdraw`) still
> brackets the interval a grid may live in. Read §15; do not read this as history
> of it.
