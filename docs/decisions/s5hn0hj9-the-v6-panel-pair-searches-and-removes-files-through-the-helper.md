# ADR-s5hn0hj9 — The v6 panel pair searches and removes files through the helper

**Status** Proposed for the review of ALX-3985 (nocx-e6kmg.43). Date: 2026-12-13.
Supersedes the wire identity in ADR-dtdpvvyb upon acceptance. This includes
the mixed-pair handshake rules. Its transfer decisions still apply.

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
1.16.2-panel.8. The helper hello moves from 55 to 56 so the existing update path rejects a
helper without the removal operations before the panel uses it. Discovery
protocol 111 fingerprints the panel contract and the helper ABI.

Keep the v5 channel in service for v5 builds until promotion is approved.
Verify the matching signed v6 component and the rebuilt local and SSH helpers
as a pair before exposing the new launcher. The installer rejects a manifest
with the wrong bridge protocol, and the launcher withholds the URL on a mixed
handshake.
