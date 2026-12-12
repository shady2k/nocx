# ADR-dtdpvvyb — The signed v5 panel pair transfers files

**Status** Accepted by the Development Coordinator (2026-12-12, ALX-3802, nocx-e6kmg.29).
Supersedes §4 of ADR-95c7kv0s.

The embedded Files applet runs without Wails. Native WebKitGTK saved an
attachment from the sandbox, while WKWebView on the pinned Wails version
stopped consuming the same response before EOF. Files needs a save path that
works in both webviews under the existing frame policy.

The manifest, launcher and authenticated hello use `davish-panel-v5`. Both
v4/v5 cross-pairs refuse the bootstrap before publishing a URL. Rollback
replaces both sides together or disables the panel.

`FilesDownload` opens a read on the frame's private host bridge. The frame
passes only its prepared ticket to the parent. The parent checks the exact
origin and current iframe source. The coordinator reserves the ticket for
its owning window, frame, live session and helper generation. It admits one
reservation for a native dialog at a time per window and rechecks the binding
and ticket expiry after the dialog. A successful choice consumes the ticket
and hands the pinned source to the existing transfer registry. The window
saves through its existing native download writer and atomic installation.
The frame receives the outcome code alone. The frame policy and capability
set remain those of ADR-95c7kv0s.

`FilesUpload` receives browser multipart data on the existing panel server.
The socket acknowledges bounded chunks after the coordinator stages them.
The coordinator computes SHA-256 while receiving them and authorizes one
`files.edit` effect, with the full expected version of an existing target
or the absent condition. The helper stages an approved upload and checks
that condition at `fs.write.commit` under the same fence as editor writes.
Frame retirement, disconnect or explicit cancellation ends uncommitted work.

Publish the matching signed `1.16.1-panel.5` component before merging the
launcher floor. The release check exercises a real click and verifies the
name, size and SHA-256 of a file above 1 MiB on macOS and Linux. An interrupted
download must leave no partial destination. A missing file, unverified
save or wrong digest fails the check.
