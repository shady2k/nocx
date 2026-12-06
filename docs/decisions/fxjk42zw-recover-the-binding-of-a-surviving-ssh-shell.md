# ADR-fxjk42zw — Recover the binding of a surviving SSH shell

Date: 2026-12-06

Status: Proposed (`nocx-9nn0s`, ALX-2981)

[ADR-31s960fj](31s960fj-a-readopted-shell-publishes-what-is-known-and-never-a-guess.md)
defined `unknown` for a surviving shell whose transport could not be confirmed.
An SSH rebind failure previously left that observation in place indefinitely.
Reopening the pane would ask the registry to adopt a session it already holds.

The pane driver keeps the recovery attached to the surviving session's pane
lifetime. It retries the existing binding operation four times with delays of
one, two, four and eight seconds. Each attempt has a five-second deadline. The
driver shows `reconnecting` during that window and accepts a connection fact
from the helper before publishing the recovered binding. A successful naming
RPC alone conveys no transport state.

After exhaustion the driver publishes `failed(readopt-bind)` and offers
`Reconnect` with zero shells ended. The existing `pane.reconnect` request
consumes that offer and runs one binding attempt. The same offer returns if the
attempt fails. Closing or replacing the pane retires the recovery and fences
late results. The running shell stays registered throughout. The SSH helper
still owns connection facts, and the pane driver still owns the offer (AD-4).
Protocol 73 adds the failure cause to the existing notification (AD-1).

`TestReadoptReplaysPaneConnectionAndEnablesPanelsOverTheWire` exercises a
transient refusal and `TestReadoptReconnectRecoversTheRegisteredShellOverTheWire`
exercises the offer after exhaustion. `TestReadoptRecoveryCannotBindAfterThePaneMoves`
covers a result that arrives after close or replacement.
