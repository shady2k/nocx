# ADR-kb39ezpx — The selected SSH mode chooses the shell owner

- Date: 2026-12-17
- Status: Accepted by the owner in ALX-4511
- Work: `nocx-8odvb`
- Narrows the shell order described in [ADR-bdq2sbjy](bdq2sbjy-a-connected-panes-second-press-opens-a-shell-with-blocks.md)
  and extends [ADR-727g63tr](727g63tr-the-far-helper-is-a-fact-of-the-connection-and-panels-reach-the-host-only-through-it.md).

The authenticated host record and the existing consent decision choose the owner
before the first shell opens. Helper mode opens every new shell on the remote
helper. A slow or refused remote open stays pending or fails on the pane's
Reconnect path. Script and raw select this machine's helper, even on a host with
a serving remote helper. Existing panes retain their original owner when they
reattach, including across a helper upgrade. Duplicate makes a new selection.

The connection's helper decision can find and use an installed generation as
soon as it has an authenticated link. On a healthy link, a pending helper-mode
open also permits a consented first install before any shell channel exists.
The background decision still requires a ready shell if no helper-mode open is
waiting. The connection actor coalesces requests and owns the installation. A
cancelled open stops waiting and cannot use a late install to start a shell.

This removes the race between helpers for one pane. The previous race could
route input to a temporary shell and later offer a shell belonging to a
different process. Each new pane now makes one spawn claim on its chosen
helper. Selection uses the existing host-key and consent checks, and the
transport and helper protocols keep their current shapes.
