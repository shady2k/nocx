# ADR-e6g0r2jv — A native window drop is carried on the discovery socket

- **Date** 2026-12-04
- **Status** Accepted
- **Task** nocx-4qlbd
- **Extends** [ADR-0104](0104-a-version-change-replaces-the-coordinator-and-keeps-its-helper-sessions.md) and [ADR-0036](0036-an-http-upload-route-beside-the-websocket.md)

## Context

The desktop window receives a file-manager gesture and the coordinator owns
the upload source store. A source path is chosen on the desktop. The renderer
can address a destination, so it must never be able to name the source. The
stock Wails file-drop callback round-trips paths through JavaScript. An
authenticated discovery socket identifies the same desktop user and cannot
itself attest where the original paths came from.

## Decision

Patch the pinned Wails release at the GTK3 and AppKit drop receivers. GTK3
requires a foreign Xdnd source and a matching drop context before asking GLib
to convert local file URIs. AppKit takes the paths from an external dragging
source. The patch keeps those paths in the native window from capture until a
reply consumes the gesture or the window revokes it. The renderer receives
coordinates and an opaque, expiring identifier and replies with a hit-tested
surface and session. The native window supplies the identity of the replying
window. Unsupported platform backends leave native file drops disabled.

The window sends one bounded, version-checked discovery request for an
accepted gesture. The coordinator's existing source store checks the named
session and sends `files.dropped`. Local terminals insert the quoted absolute
path without minting a ticket. SSH terminals, the Files panel and the API
import ask use their existing consumers. The Files panel uses the revealed
folder even when the pointer was over a folder row. Existing WebSocket
binding checks still govern where a ticket can be redeemed.

The frame limit covers the source store's capacity and JSON escaping of every
path. Idle connections allocate only the normal reader buffer. One drop can
be reading the filesystem at a time. The worker keeps its slot during a stuck
filesystem call and discovery cancels the request before waiting for its
connections to close. A canceled drop closes a late handle and publishes no
tickets or notification. The window reports failures and partial selections
through the existing toast surface.

## Validation

The GTK3/X11 prototype verified real gestures from an external file manager,
including paths containing spaces, literal percent escapes and Unicode. The
pinned patch carries the tests for per-window consumption, expiration,
revocation and duplicate native delivery. The AppKit build is checked in
macOS CI. Live Finder acceptance is recorded separately against the shared
nightly candidate in nocx-uafr4.1.
