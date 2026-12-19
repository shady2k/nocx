# ADR-1m94gcms — The upload picker returns the selection over discovery

Date: 2026-12-18

Status: Proposed (nocx-ktfvc). Extends ADR-e6g0r2jv and ADR-0036.

The coordinator cannot trust an ordinary `dialog.file` answer as a source:
the renderer can write any path into that answer. After the process split
this left desktop Files without a working upload picker.

Keep the shared dialog admission gate. Direct `dialog.upload` to the window
that called `dialog.openFileForUpload`. Broadcasting could open a second
picker or let a browser dismiss the request before the person chose a file.
Register the broker request ID before delivery. Wails accepts just that ID,
opens a single-file dialog and sends the selection and ID through the bounded
native drop channel. A picker reply has exactly one path and a single
`uploadRequest` attribute. No DOM target can produce that attribute.

The coordinator consumes the ID once, opens the file and retains the ticket
until the initiating window acknowledges success. A WebSocket answer alone
cannot supply a file. Cancellation, failure and disconnection retire the
selection, including a file that finishes opening later. The existing
`files.upload` claim and destination checks apply. Browser uploads continue
to stream the bytes of the browser's `File`.
