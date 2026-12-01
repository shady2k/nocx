# ADR-yvn8xk61 — Retire protocol 25 sessions by profile

- **Status:** Accepted (2026-12-01, ALX-2329, nocx-vh2hr.1.32)
- **Date:** 2026-12-01
- **Related decision:** [ADR-0104](0104-a-version-change-replaces-the-coordinator-and-keeps-its-helper-sessions.md)

The released v0.8.1 helper uses protocol 25 and serves an account-wide
socket. Two coordinators with separate profiles can use the same helper
generation. A peer UID and the generation's full hash identify the helper
that answered. Its shared socket gives neither profile exclusive ownership
of the daemon or of its other sessions.

Before an incompatible update, the window shows a warning using the
helper protocol from the signed update manifest. Confirmation carries the
digest of that signed offer through apply. A missing protocol produces a
warning about possible session loss.

At coordinator startup, a bounded cleanup connection may ask a running
protocol-25 helper to close the full host session identifiers saved by the
current profile. The helper acknowledges each successful close after closing
the shell. A helper with no remaining sessions drains through its existing
lifecycle. Sessions belonging to other profiles continue to run on the same
helper.

The coordinator records the helper instance and the requested close before
sending it. After interruption it can recover from an absence confirmed by
that instance or from the verified process exiting. A refusal or timeout
leaves the close unconfirmed. Restoration reports the confirmed reason to
the affected pane and waits when no close was confirmed.

An entire helper process may be terminated for a protocol transition only
when its endpoint is exclusive to the profile, with peer UID and full
generation verification. Account-wide endpoints carry no such proof.
