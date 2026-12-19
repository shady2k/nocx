# ADR-1r60y0bm — A Helper candidate can outlive the first SSH prompt

- Date: 2026-12-19
- Status: Accepted in ALX-4688
- Work: `nocx-v7fo8` (ALX-4689)
- Supersedes: [ADR-d3ggkw9d](d3ggkw9d-a-new-ssh-pane-bounds-its-wait-for-the-helper.md)
- Owner decision: [ALX-4688, 2026-12-19 at 13:52 MSK](mention://issue/01a28def-1bba-716e-88d8-a340474547a1).
- Applies AD-4, AD-6, AD-7 and AD-9.

A Helper-mode open uses the SSH foundation §5.2 pane order after host-key
verification and authentication. Consent and platform checks still precede
deployment. The connection owns background discovery and installation.
The pane owns its pending shell candidate, which retains the original spawn
claim and ends when the pane closes or its open order ends.

The three-second pause bounds when the pane asks for an ordinary SSH PTY.
While that PTY is shown, a pending Helper candidate remains trying. The
candidate becomes ready on authenticated `prompt_ready`, or on successful
attachment for the Shell completion preference, which has no lifecycle lane.
A refusal or a preparation failure is reported in the existing attempt state
with its reason.

Once the plain PTY is bound, readiness and input admission are ordered under
the same lock. An untouched PTY is replaced quietly. If input reached it,
the existing **Blocks are ready** offer keeps the PTY live until the user
chooses **Switch to blocks**, following
[ADR-78a914cc](78a914cc-switch-to-blocks-adopts-the-ready-shell.md).
The transport commits the new binding before the order closes the old shell.
When the server refuses a second channel, the order keeps a proved candidate
or retires an unproved candidate before retrying the plain channel.

A fast Helper win still opens a single terminal shell. New tabs can use a
ready helper, and reattaching a live tab keeps its owner. Raw and Script
continue to use the local helper's SSH path. The helper protocol remains 59.
