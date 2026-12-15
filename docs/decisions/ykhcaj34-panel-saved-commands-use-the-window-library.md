# ADR-ykhcaj34 — Panel Saved commands use the window's library

**Status:** Proposed for ALX-4055 (2026-12-14, nocx-e6kmg.43).
Complements ADR-668rgf1b's Saved commands capability.

The embedded applet reads and edits the existing nocx Saved commands library.
It uses the panel's existing parent-frame messaging channel, with separate
message shapes for list and update. The parent admits these messages only
from the current Saved commands frame's origin and window. It routes them
through the window's existing library client and drops replies after the
frame retires. The component never receives the coordinator socket or a
general RPC capability. The helper and the v7 component handshake do not
change.

Only the title and body are editable through this integration. The existing
library document codec carries any other per-command fields through an edit
without exposing them in the library RPC. There is one durable copy of the
library, and no write capability for command execution or widget layout is
introduced.
