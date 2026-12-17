// The renderer's ONE door to an SSH open and its ONE reconnect call
// (ADR-ba6xet1b, design §5.6, §5.8; nocx-oalo1.5.5).
//
// The client in ipc.ts carries the socket and the session records. What it may
// NOT carry is a connection entry: `openSSHSession`, `openSSHSessionByHost` and
// the reconnect were declared there and were therefore a second owner of "how
// a connection starts" — the very thing the ADR's ratchet refuses. They live
// here, beside the store that receives the backend's answer, and every caller
// takes them from here.
//
// RECONNECT IS NOT A SECOND OPEN. The renderer sends one call — `pane.reconnect`
// with the pane and the epoch of the observation that offered the button — and
// the backend REGISTERS the work and answers {paneId, registered}. The dial and
// the replacement shell follows on pane.opened, carrying the same result
// as an open acknowledgement. Nothing here retries, back offs or
// decides whether an attempt is allowed: the offer's presence already decided
// that, and the epoch refuses a press that is about a state the person is no
// longer looking at.

import type {
  OpenAnchor,
  OpenResult,
  OpenWatch,
  SessionHandle,
  SessionSize,
  SSHOpenDestination,
  WSClient,
} from '../ipc'
import { RpcError } from '../dispatcher'
import type { TypedSSHPlan } from '../ssh-transition'
import type { PaneReconnect } from '../generated/pane.reconnect'
import type { ConnectionHelperRefreshResult } from '../generated/connection.helperRefresh'

/** The `paneId` an open names, when the pane's row exists. Absent is the
 *  ordinary state of a pane the chain has not registered yet. */
function paneParam(anchor: OpenAnchor): Pick<OpenAnchor, 'paneId' | 'park'> {
  return anchor.paneId
    ? { paneId: anchor.paneId, ...(anchor.park ? { park: anchor.park } : {}) }
    : {}
}

export class ConnectionClient {
  constructor(private readonly client: WSClient) {}

  /** Open an SSH session through a saved profile (the backend resolves the
   *  route, credential and jump host). */
  openProfile(
    size: SessionSize,
    profileId: string,
    anchor: OpenAnchor = {},
    watch?: OpenWatch,
    signal?: AbortSignal,
  ): Promise<SessionHandle> {
    return this.open(size, { profileId }, anchor, watch, signal)
  }

  /** Open an SSH session by host or alias, resolved through ~/.ssh/config.
   *
   *  No integration method travels with it: the mode is the HOST's, recorded by
   *  the connect-time ask under the fingerprint it named (ADR-727g63tr
   *  decision 1), so the open reads the record when the dial sees the key.
   *
   *  `port` is the port the person CHOSE for this destination — what Quick
   *  Connect's `host:port` means. It is part of the destination and not an
   *  option, so it sits beside `user`: a line typed as `db:2222` opened the
   *  pane's shell on 22, because the open carried no port at all
   *  (nocx-u0yy1, ALX-999/ALX-1005). Absent leaves the port to the
   *  destination's own configuration — an alias's Port directive, or ssh's 22
   *  — and the key comes off the params entirely, because `port: 0` is not the
   *  same claim as "nobody named one". */
  openByHost(
    size: SessionSize,
    host: string,
    user?: string,
    port?: number,
    anchor: OpenAnchor = {},
    watch?: OpenWatch,
    signal?: AbortSignal,
  ): Promise<SessionHandle> {
    return this.open(
      size,
      { host, ...(user === undefined ? {} : { user }), ...(port === undefined ? {} : { port }) },
      anchor,
      watch,
      signal,
    )
  }

  /** Ask the backend to resolve the typed line and park the supplied local session. */
  openTyped(
    size: SessionSize,
    plan: TypedSSHPlan,
    anchor: OpenAnchor,
    signal: AbortSignal,
  ): Promise<SessionHandle> {
    return this.open(size, plan, anchor, undefined, signal)
  }

  private open(
    size: SessionSize,
    destination: SSHOpenDestination | TypedSSHPlan,
    anchor: OpenAnchor,
    watch?: OpenWatch,
    signal?: AbortSignal,
  ): Promise<SessionHandle> {
    const params = {
      ...size,
      kind: 'ssh',
      ...destination,
      ...paneParam(anchor),
      ...(anchor.restore ? { restore: true } : {}),
    }
    const typed = 'typedOptions' in destination
    if (typed) {
      // Match the transport's ordinary 64 KiB frame budget, including the
      // dispatcher envelope, request ID and mutation identity.
      const frame = JSON.stringify({
        jsonrpc: '2.0',
        id: Number.MAX_SAFE_INTEGER,
        method: 'open',
        params,
        origin: 'person',
        mutation: '00000000-0000-0000-0000-000000000000',
      })
      if (new TextEncoder().encode(frame).length > 64 * 1024) {
        return Promise.reject(
          new RpcError('Typed SSH exceeds the open request budget', -32015, {
            reason: 'typed-option',
          }),
        )
      }
    }
    return this.client.dispatcher
      .call<OpenResult>('open', params, signal, {
        announced: watch,
        ...(typed ? { awaitCancelAnswer: true } : {}),
      })
      .then((result) => this.client.adoptOpen(result, size))
  }

  /**
   * The person's one action on a connection that is not usable: register the
   * reconnect with the backend.
   *
   * The answer is an ACKNOWLEDGEMENT, not a session: `{paneId, registered}`.
   * The dial is observed on pane.connection; pane.opened answers with the
   * replacement open result, which the pane adopts. Treating this result as an open
   * ack (the branch's first defect) adopted nothing and threw on every press.
   *
   * The epoch is the observation's own — the one whose button was pressed.
   * A press carrying anything else is about a state the person is no longer
   * looking at, and the backend refuses it with `stale connectionEpoch`.
   */
  async reconnectPane(
    paneId: string,
    connectionEpoch: number,
    action?: 'open-plain' | 'soft',
  ): Promise<void> {
    const result = await this.client.dispatcher.call<PaneReconnect>('pane.reconnect', {
      paneId,
      connectionEpoch,
      ...(action === undefined ? {} : { action }),
    })
    if (
      typeof result !== 'object' ||
      result === null ||
      result.paneId !== paneId ||
      result.registered !== true
    ) {
      throw new Error('nocx: pane.reconnect did not register this pane')
    }
  }

  /**
   * The person's one action on the far HELPER axis: redial a helper that was
   * serving and is gone (ADR-727g63tr decision 2).
   *
   * The press is the same shape as the reconnect's — the pane and the epoch of
   * the observation whose button was pressed — and the answer is an
   * acknowledgement, `{connectionId, refreshed}`. The redial and its hello are
   * observed on pane.connection; this call waits for neither and never
   * installs. It draws nothing yet: the surface that offers the button is a
   * later stage, and this is the one typed way it will press it.
   */
  async refreshHelper(paneId: string, connectionEpoch: number): Promise<string> {
    const result = await this.client.dispatcher.call<ConnectionHelperRefreshResult>(
      'connection.helperRefresh',
      { paneId, connectionEpoch },
    )
    if (
      typeof result !== 'object' ||
      result === null ||
      typeof result.connectionId !== 'string' ||
      result.connectionId === '' ||
      result.refreshed !== true
    ) {
      throw new Error('nocx: connection.helperRefresh did not accept the refresh')
    }
    return result.connectionId
  }
}
