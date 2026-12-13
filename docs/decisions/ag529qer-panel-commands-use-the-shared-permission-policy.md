# ADR-ag529qer — Panel commands use the shared permission policy

- **Status:** accepted (2026-12-12)
- **Date:** 2026-12-12
- **From:** `ALX-3500`, `nocx-e6kmg.8`; owner decision, 2026-12-12.
- **Supersedes:** The separate refusal on classification uncertainty in [ADR-9k5c1863](9k5c1863-one-authorized-panel-exec-crosses-the-helper.md) and decision 3 of [ADR-95c7kv0s](95c7kv0s-the-signed-v4-pair-uses-the-shared-davish-transport.md), only for that condition.

## Context

The panel fork uses a shared command transport. A panel-specific classifier and
built-in grants for particular modules made the permission result depend on which
screen issued a command. A separate refusal on incomplete classification also
prevented the operator from deciding through the existing permission interface.

## Decision

Evaluate the actual command through the canonical `session.run` classifier and
invocation policy under the server-assigned `server-panel` principal. The fixed
raw-command and invocation floor checks apply before the permission decision.
The shared policy determines how to handle uncertain invocations, including
when to ask. Dispatch requires a policy permit or approval where the policy
allows it. Each invocation is bound to its actual argv or shell line and its
stdin digest. The policy has no module-specific classifications or built-in
command grants.

The existing resource scope checks, principal separation, host binding,
revocation, and protected sudo dialog remain in force. The panel receives no
credential or sudo secret. The named helper exception and the transport
constraints in ADR-9k5c1863 remain in force.

## Consequences

Previously exempt reads can ask for approval on a clean profile. Operators can
apply their own panel policy and save rules for invocations the shared evaluator
supports. The same command has the same policy result across panel modules.
