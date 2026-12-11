# ADR-9k5c1863 — One authorized panel exec crosses the helper

- **Status:** accepted (2026-12-11)
- **Date:** 2026-12-11
- **From:** `ALX-3500`, `nocx-e6kmg.8`; Development Coordinator decision, 2026-12-11.
- **Related:** [ADR-95c7kv0s](95c7kv0s-the-signed-v4-pair-uses-the-shared-davish-transport.md); [remote-helper design D3](../../.internal/specs/2026-08-13-remote-helper-design.md#d3-in-full-why-there-is-no-exec-operation-at-any-privilege).
- **Supersedes:** D3's absolute prohibition, only for the single panel operation specified below. D3 remains in force for every other helper operation.

## Context

The v0.10 charter requires the stock davish modules through the shared transport and the existing nocx effect pipeline. ADR-95c7kv0s therefore admits panel exec, while D3 prohibits any helper operation accepting argv. The stock `audit.Runner` also sends shell constructions: treating `line` as argv or banning shell syntax would break those modules. Retaining D3 without exception would prevent delivery of the charter; rewriting modules into named operations exceeds its fork boundary.

## Decision

The helper accepts executable commands from the trusted nocx server over its private SSH channel or local socket, as with its session service. **The helper does not independently establish panel authority.** The server owns the window, session, connection-generation and module binding, assigns the `server-panel` principal itself, and uses the existing pi effect classifier, confirmations, isolated saved rules, sudo dialog and audit. A client-supplied principal cannot grant authority. There is no generic exec exposed to the browser iframe, nor direct SSH or Vault access in davish.

Exactly one explicitly named internal service/operation pair may accept panel exec. The implementation must name the pair in both `host.Register` and `TestNoOperationAcceptsArgv`; this is an exact pair exception, not a service-wide or shape-wide exemption. Every other current or future operation remains subject to D3. The pair is internal to the existing helper transport, not a second public endpoint.

An invocation has exactly one of a nonempty `argv` list or a nonempty UTF-8 `line` without NUL. The helper runs `argv` directly with `exec.CommandContext`, without a shell; it runs `line` with POSIX `sh -c`. Before either reaches the helper, the server binds the actual invocation and stdin hash to the existing `session.run` effect path under `server-panel`. In particular the classifier and authorization must see the actual shell line, not a rewritten or truncated approximation. If safe classification or authorization is unavailable, return `policy_denied` and do not call the helper. Confirmation cannot authorize a different invocation or stdin. Recheck the binding and authority after confirmation and before dispatch.

Bound stdin and output; return stdout, stderr and exit status separately from transport errors. Cancellation terminates the process group with D10 escalation. Closing the panel or losing SSH revokes the binding and cancels unfinished work; it does not undo completed effects or terminate the user's terminal.

## Delivery and checks

This record, the index entry and the D3/ADR-95c7kv0s linkage ship in PR 2 together with the exact registration and audit exceptions, the operation, and negative tests. Tests must show that another service/operation accepting argv is rejected, a forged principal grants nothing, cancellation reaches the process group, and revocation prevents execution, including after a pending confirmation. Also test mutually exclusive inputs, real shell syntax, the exact line and stdin hash reaching classification, fail-closed authorization, bounded streams, and exit versus transport errors. The assembled signed pair must exercise the actual panel path as required by ADR-95c7kv0s.

## Consequences

Stock shell-using modules can work without a second effect pipeline or per-module rewrites. This deliberately gives the trusted server a broader helper capability: compromise or a mistake in its authority binding or classifier can cause arbitrary commands to run on the selected host. The helper's former independent no-argv guarantee no longer holds for this one operation; private transport and server-side policy limit exposure but do not recreate that guarantee. Revisit if the shared effect pipeline cannot safely classify real invocations, or if the server is no longer trusted; fail closed in the meantime. Removing the operation and restoring the unconditional gate reverses the exception but disables the affected panel actions.
