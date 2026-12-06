# ADR-tjxv83z6 — A sudo password reaches sudo through one host-owned, one-shot ticket whose trust boundary is the UID

- **Status:** Accepted (owner's decision 2026-12-04 23:17 MSK, option B; implementation
  starts local-only and is not enabled until the gates in "What is not decided here" hold)
- **Date:** 2026-12-05
- **Related:** `nocx-dks7q` (ALX-2839, ALX-2840 design, ALX-2847 plan, ALX-2878
  implementation); AD-1, AD-6, AD-7, AD-8, AD-9, AD-10;
  [ADR-0004](0004-input-ownership-and-editor-abstraction.md) (no sniffing the stream);
  [ADR-0024](0024-authenticated-shell-integration-channel.md);
  [ADR-23dn5775](23dn5775-only-backend-lifecycle-facts-author-command-blocks.md);
  [ADR-8eej3e66](8eej3e66-every-operation-is-catalogued-with-its-lifetime-and-busy-is-not-an-answer.md).
  Supersedes nothing: no accepted record decided how an agent's sudo is answered.

## Context

An agent command that contains `sudo` stops at a password prompt nobody can
answer: the model must never see the password, and typing it into the PTY puts it
in scrollback, history and the model's own output window. The owner approved a
card in which the person types the password once, and asked that it never reach the
model, the PTY, scrollback, command history, logs or artifacts.

Two independent Linux runs (ALX-2846, ALX-2852; sudo 1.9.15p5, `pam_unix`,
`ptrace_scope=1`) measured what a design may lean on:

- `sudo -A` runs `SUDO_ASKPASS`; its stdout is sudo's private pipe, untouched by
  `2>/dev/null`; descriptors above 2 are closed, so identity cannot be inherited and
  has to travel by path.
- A wrong password makes sudo start a **new** askpass process per try (three by
  default); EOF or an empty answer ends it after one.
- The exit status of a pipeline such as `sudo … 2>/dev/null | sort | head -1` says
  nothing about sudo.
- An askpass is a descendant of sudo, not always a child (`sudo id | sort`,
  `sh -c 'sudo id; …'`); `/proc/<sudo>/exe` is unreadable to the caller.
- A neighbour of the same uid that knows the path and the ticket id, and even forges
  a pid, can be told apart only by facts the kernel supplies (pid + start time,
  ancestry). A same-uid process can always read this user's memory and files anyway.

The Architect's review (ALX-2863) therefore blocked option "origin by process
ancestry is enough" on counter-example S9: another process of the same uid on the
same host. The owner lifted that block.

## Decision

**1. The trust boundary is the UID, like `sudo`, `ssh-agent` and `gpg-agent`.** No
separate isolated shell or runner beside the current PTY is built. The risk S9 —
another process of the same uid asking for, or racing, a card — is **accepted**, by
the owner, and is not to be re-raised in review as a defect of this design. Every
other property below stays hard.

**2. One owner on the host: `internal/sudoask`.** A _ticket_ per agent command that
contains a sudo: one unix socket and one entry point named by a 128-bit random id, in
a directory that is a real directory, owned by the user and mode 0700. Both ends
re-check that directory; the broker accepts only a peer the kernel reports as the
user's uid, and the askpass client refuses a socket another uid owns and a server
another uid runs. The id travels in `argv[0]` of the entry point sudo executes
(`askpass-<id>`), because nothing inherited survives sudo.

**3. The card says what the server knows, not what a process says.** Host, account
and command come from the plan prepared before the run (AD-7: the attempt identity is
minted by the server). sudo's own prompt text is never read or shown. Nothing is
derived from the terminal stream, a title or an OSC (AD-6, ADR-0004).

**4. One prompt at a time, each real retry a new request.** A ticket has at most one
open request and a bounded number of them per command (five, above sudo's default of
three). A wrong password is answered by sudo asking again: that is a new request id
and a new card; the old answer is not reusable and the command is not re-run. The
broker does not announce "wrong password": PAM may send another challenge, and one
more call to askpass is not proof of failure.

**5. Answers come from one renderer connection.** The ticket names the connection
that received the run; an answer from any other is refused without consuming the
request. There is no broadcast, no MCP or tool path, no snapshot or replay of the
card (AD-9: a secret is never replayed).

**6. Revocation is one transition, and it is immediate.** Cancel, Stop, the end of
the command, a lost renderer or link, a generation change and shutdown all revoke
the ticket through the same locked transition: the socket and the entry point are
removed, a waiting request is closed with **no bytes**, and a late or doubled answer
is refused. A request whose answer was already committed cannot be taken back; the
revocation says so (`SecretReleased`) and its caller stops the **same attempt**.
Revocation is not Stop: ending the command stays with the run lease and the foreground
signal ladder (AD-8). Cancel on the card revokes the whole ticket; the agent gets a
separate fact for it, not "wrong password".

**7. The secret has one path.** Input field → authenticated loopback WebSocket →
host process → ticket socket → stdout of the entry point → sudo's pipe. It is never in
argv, the environment, the PTY, stdin of the command, a log, a trace, a report, the
vault, SQL, command history or the model's context. Copies this code holds are
overwritten on every outcome; copies the JS and Go runtimes hold are not claimed to
be. A password is rejected, never truncated, when it is empty, contains NUL, CR or LF,
or exceeds 255 bytes — the one range verified (256 on one sudo build is a property of
that build, not a general limit).

**8. Unverified paths fail early.** The interactive card is a Linux-local capability
today. macOS (peer credentials differ, `sudo` builds differ), SSH with a helper, and
Plain SSH are **not** claimed: on them a recognised `sudo` is refused before anything
is written (`sudo_interactive_unavailable`), never answered by hoping `-n` is honoured.
Each is enabled by its own measured run, not by this record.

## Consequences

- A new package owns the password's lifetime; the run lease, the signal ladder, the
  broker (`request_broker.go`) and the renderer's block frame keep theirs. Wiring adds
  a presenter that addresses one connection, and `session.sudoPasswordRequested` /
  `session.sudoPasswordResolved` with their schemas and over-the-wire checks, in the
  commit that introduces them.
- A process of the same uid can ask for a card while an agent's command with a ticket
  is running, and can read this user's memory regardless. The card shows the
  command, so a prompt the person did not expect is visible; it is not prevented.
- On a compromised host, a compromised sudo/PAM, or a remote machine that is not
  trusted, the password is exposed; on the SSH route the far machine receives it by
  design. A verified host key protects the link, not the host.
- Rollback is switching the capability off on the host and reverting the wiring; no
  migration, no SQL.

## What is not decided here

The wire bump and helper ABI number, the launcher that rewrites the supported
`sudo …` form into an entry that sets `SUDO_ASKPASS` and reports sudo's own exit
status (a pipeline's last status is not it), the renderer card, and the macOS and
SSH enablement. Each is a later commit or record; none is implied by this one.
