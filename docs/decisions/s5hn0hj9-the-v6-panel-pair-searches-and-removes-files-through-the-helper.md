# ADR-s5hn0hj9 — The v6 panel pair searches and removes files through the helper

**Status** Proposed for the review of ALX-3985 (nocx-e6kmg.43). Date: 2026-12-13.
Updates the wire identity in ADR-dtdpvvyb.

Files search walks the frame's existing helper-backed filesystem. It reads
directory entries and text using the same bounded reads as the Files surface.
The panel can cancel a search without retiring the frame.

Deletion carries the version from FilesPlanRemove. The server-panel effect
policy sees the requested path and the canonical entries in the plan. The
helper compares the host snapshot after approval. It removes the approved
entries from the leaves up and stops on a changed entry or a refused removal.
Removing a directory can end partway if the host changes or permission fails
after some entries have already been removed. Disconnect revokes pending
approval and cancels unfinished work.

An older v5 launcher closes its bridge on an unknown file operation. The
launcher, authenticated hello and signed component manifest therefore move to
davish-panel-v6 together. The first compatible signed component is
1.16.2-panel.8. Distribution needs that component and helpers that advertise
the plan-remove and remove operations before this launcher ships.
