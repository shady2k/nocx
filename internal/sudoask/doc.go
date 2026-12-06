// Package sudoask is the host-side owner of the one-shot channel that carries a
// person's sudo password to the sudo an agent command started, and nowhere
// else (ADR-tjxv83z6, nocx-dks7q).
//
// WHAT IT OWNS. A [Ticket] per agent command that contains a sudo: one unix
// socket, one askpass entry point that names it, and one state machine for
// every prompt sudo raises while that command runs. It decides whether a
// request for the password may become a card, delivers the answer to the one
// askpass process that asked, and revokes the ticket on every ending —
// Cancel, Stop, a lost renderer, the command finishing — so that a late
// answer reaches nobody and the next command inherits nothing.
//
// WHAT IT DOES NOT OWN, and must not grow into:
//
//   - Stop (AD-8). Revoke ends the PASSWORD's lifetime; ending the command
//     stays with the run lease and the foreground signal ladder. Revoke
//     reports whether the secret had already left, so that its caller stops
//     the SAME attempt instead of this package inventing a second Stop.
//   - Who the command is. The attempt identity is minted by the server (AD-7)
//     and handed in; nothing here reads a terminal stream or a title to
//     learn it (AD-6, ADR-0004).
//   - The card. A [Presenter] shows and closes it; the renderer answers
//     through [Broker.Resolve], and only the connection that was named at
//     [Broker.Open] may.
//
// THE TRUST BOUNDARY IS THE UID (owner's decision 2026-12-04, option B). The
// socket sits in a directory only this user can enter, the broker refuses any
// peer the kernel says is another uid, and the askpass client refuses a
// socket another uid owns. A different process of the SAME uid can connect:
// that risk is accepted and written down in the ADR — it is the boundary
// sudo, ssh-agent and gpg-agent draw. What stays hard is everything after:
// the secret is typed once into a field, travels loopback WebSocket → this
// socket → the stdout pipe of sudo, and is in no argv, environment, PTY,
// scrollback, history, log, trace, ledger or model context on the way.
package sudoask
