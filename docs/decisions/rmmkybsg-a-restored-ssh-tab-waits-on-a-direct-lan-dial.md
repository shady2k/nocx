# ADR-rmmkybsg — A restored SSH tab waits on a direct LAN dial

- **Status:** Proposed (`nocx-iy5py`, ALX-2650).
- **Date:** 2026-12-04

## Context

On macOS a saved SSH tab can be restored while the Local Network prompt is
still pending. The owner saw `EHOSTUNREACH` and had to retry each tab after
allowing access. [TN3179](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy)
describes this early denial for BSD sockets and calls for retry logic. The
same socket error can also mean the host is offline.

## Decision

Under AD-4 and [ADR-0057](0057-on-your-own-machine-there-is-no-tier-a-fallback.md), the
local helper owns the SSH dial. On macOS 15 and later it uses the numeric
endpoint the TCP dial already tried when reporting `EHOSTUNREACH`. A
read-only routing socket query checks for a direct route through a live
broadcast-capable interface. It works with ordinary names as well as literal
addresses and excludes SSH jump routes, gateways and point-to-point tunnels.
If resolution never reached a TCP attempt, or the route cannot be
established, the original failure stands.

The existing helper refusal keeps code `unreachable`. Its optional
diagnostic details can identify the specific direct LAN failure. The
coordinator stops that open at the first such refusal and releases this
attempt's provisional hold before giving the renderer a typed `open` error
under AD-1. This lets the renderer own the next attempt for that tab.
Keeping the helper's existing refusal and
handshake version allows the coordinator to continue adopting live sessions
from an older generation.

The renderer keeps the restored tab in its existing opening card and readiness
flow while retrying the same `open`. The first refusal starts a 30-second
budget that includes in-flight attempts. Retries wait one second initially and
double the delay up to eight seconds, giving a person time to answer while
limiting repeated opens. Cancel withdraws the current call or pause and keeps
the tab available for Retry. On expiry the card points to Local Network
settings and asks the person to check the host.

[ADR-qy0pf1va](qy0pf1va-the-darwin-helper-owns-its-responsible-code-from-spawn.md)
still governs responsible code. The
[two-artifact procedure](../agents/macos-helper-identity.md#compare-the-processes-that-macos-attributes-the-two-dials-to)
records the evidence needed to investigate grant persistence.
