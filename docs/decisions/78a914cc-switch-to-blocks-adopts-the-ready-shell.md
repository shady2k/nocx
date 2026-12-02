# ADR-78a914cc — Switch to blocks adopts the ready shell

- **Status:** Accepted (ALX-2256)
- **Date:** 2026-11-30
- **Supersedes:** [ADR-bdq2sbjy](bdq2sbjy-a-connected-panes-second-press-opens-a-shell-with-blocks.md)
  for how the backend handles the press once a candidate proves integration.

The open order keeps a proved candidate hidden while the person uses the plain
shell. When the person confirms Switch to blocks, the same `pane.reconnect`
request and epoch authorize the order to adopt that candidate through the
existing pane swap. The swap installs the candidate's transport state and moves
the pane binding before the order ends the plain shell. If the candidate fails
or the pane closes before adoption, the order tears down the candidate.

This gives the press a shell that already proved integration. Reopening could
hit the same pause again, and the unified SSH open path could take back the
shown plain shell using its reconnect record.
