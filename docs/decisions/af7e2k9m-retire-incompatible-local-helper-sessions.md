# ADR-af7e2k9m — Retire incompatible local helper sessions

- **Status:** Accepted (ALX-2329, nocx-vh2hr.1.32, ALX-2332 review)
- **Date:** 2026-12-01
- **Supersedes:** [ADR-yvn8xk61](yvn8xk61-retire-protocol-25-sessions-by-profile.md)'s
  protocol-25 restriction and its inference about the cause of an absent session.

The frozen cleanup exchange works with older local helpers from protocol 25
through the last protocol before the current version. The coordinator selects
the wire version from the socket name, verifies its peer UID and full
generation during the handshake, and sends `close-session` only for saved
session IDs from this profile. A shared daemon drains when its last session
ends. It receives no process-wide shutdown signal.

Cleanup persists one batch of intentions before sending closes and another
batch for their outcomes. Only a successful close reply proves the update
ended a session. A verified absence allows recovery without attributing the
end to the update. A timeout or refusal leaves the outcome pending.

A retry requests the outcome for the affected pane again. Once the window
reports the confirmed reason, it acknowledges the exact ended session so
its journal entry can be discarded. A later session in the same pane
supersedes the previous session's reason. Undelivered reasons expire on the
same retention bound as unreconciled sessions.
