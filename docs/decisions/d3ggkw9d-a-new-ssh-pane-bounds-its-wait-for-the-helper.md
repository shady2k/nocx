# ADR-d3ggkw9d — A new SSH pane bounds its wait for the helper

- Date: 2026-12-18
- Status: Superseded by [ADR-1r60y0bm](1r60y0bm-a-helper-candidate-can-outlive-the-first-ssh-prompt.md)
- Work: `nocx-gsp32` (ALX-4575)
- Supersedes [ADR-kb39ezpx](kb39ezpx-the-selected-ssh-mode-chooses-the-shell-owner.md).
- Applies AD-4, AD-6 and AD-7 and restores the shell-first order of [ADR-akhhb098](akhhb098-an-ssh-connection-has-one-owner-and-the-shell-comes-first.md).

After host-key verification and authentication, the verified fingerprint selects
the saved mode. Explicit Raw and Script use the local helper's SSH channel.
They skip remote helper discovery. For a host that has consented to Helper, the
connection actor discovers the installed generation. Installation is background
work and starts on a healthy connection once a shell channel is available.

A first open in Helper gives the remote helper three seconds after sign-in to
establish an accepted domain and report `prompt_ready`. The existing pane order
holds the candidate out of view while it waits for that proof. If the wait
expires, the order cancels the candidate and opens the ordinary SSH PTY. Only
the chosen shell is published to the pane. The budget bounds the helper wait.
The ordinary PTY still needs its own server response. A tab opened with the
existing Shell completion preference has no lifecycle lane. For that tab, the
same budget covers opening and attaching the helper-owned PTY.

A late candidate or completed installation cannot move the pane or get its
input. New tabs can use the ready helper. Explicit switching remains governed
by [ADR-78a914cc](78a914cc-switch-to-blocks-adopts-the-ready-shell.md)
and [ADR-bdq2sbjy](bdq2sbjy-a-connected-panes-second-press-opens-a-shell-with-blocks.md).
Reattaching a live tab keeps the original owner. The ordinary SSH shell cannot
preserve its remote PTY across a lost SSH connection. Helper protocol 59 and
the host-key, authentication and consent checks continue to apply.
