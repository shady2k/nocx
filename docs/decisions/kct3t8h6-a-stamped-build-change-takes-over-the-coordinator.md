# ADR-kct3t8h6 — A stamped build change takes over the coordinator

- **Status:** Accepted (owner decision in ALX-2706, 2026-12-04; `nocx-tco`)
- **Date:** 2026-12-04
- **Supersedes:** ADR-0104's same-Version reuse and verification rules for stamped builds.

Nightly builds can share a version, and rebuilding a commit can produce a
different signed build. A restarted desktop window had been using an earlier
server indefinitely. The updater accepted that server's health report and
removed the rollback journal.

The launcher compares version, commit and build timestamp for stamped windows.
A mismatch takes the existing ADR-0104 takeover path before the discovery
protocol check. Unstamped windows continue to compare version and protocol.
The replacement must match the window before the renderer connects. The
coordinator detaches its channels on shutdown. The existing helper retains
live sessions and their recorded bindings, subject to the helper protocol's
existing compatibility rules (AD-2, AD-7, AD-8).

If stopping the coordinator fails during an update, the launcher may attach only
after verifying that the same, protocol-compatible peer still answers. The
installed window's health report then records the existing held state and
preserves the rollback journal. An unverifiable or incompatible peer cannot
serve as the fallback. The update can finalise once both processes match the
signed target's version, commit and exact build timestamp. About and copied
diagnostics identify the window and server when the update is held.

Discovery protocol 66 adds the build timestamp. The discovery decoder can still
read the older response without a timestamp so the launcher can identify the
old daemon and take it over.
