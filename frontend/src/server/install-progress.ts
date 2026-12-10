// install-progress — which panel tab a serverpanel.installProgress frame
// belongs to (ALX-3512).
//
// WHY THIS IS A MODULE AND NOT A FILTER IN THE CALL SITE. Two tabs of one window
// share one WebSocket: the backend addresses the notification at the socket that
// asked, which is the whole window, so a subscription that matched only the
// method would draw another tab's download. The id is the only thing that tells
// the two apart, and the same id stops the other half of the same defect — a
// frame left over from a cancelled attempt repainting the attempt that replaced
// it (a retry mints a new id, so the stale frame is somebody else's).
//
// The renderer mints the id because only it knows which attempt is its own; the
// backend echoes it, and a SUBSCRIBER that does not recognise the id ignores the
// frame. That is an ordinary case, never an error: the tab that receives
// somebody else's download has nothing to draw and no reason to complain.

import type { ServerpanelInstallProgress } from '../generated/serverpanel.installProgress'
import { uuidv7 } from '../layout/uuid7'

/** The one shape of a subscription this module needs, so a test substitutes a
 *  fake rather than a whole dispatcher. */
export interface InstallProgressSource {
  subscribe(method: string, handler: (params: unknown) => void): () => void
}

/** Mint the id of ONE attempt. A retry after a cancel is a new attempt and
 *  therefore a new id — that is what makes the cancelled attempt's last frame
 *  harmless instead of a repaint of the new one. */
export function newInstallId(): string {
  return uuidv7()
}

/** Every frame is checked, not trusted: the wire is a party to the contract and
 *  a shape that drifted must not reach the surface as `undefined` halves of a
 *  bar. A frame for another attempt is dropped here, where the reason is on
 *  record, rather than in the surface as a conditional. */
function isInstallProgress(value: unknown, installId: string): value is ServerpanelInstallProgress {
  if (value === null || typeof value !== 'object') return false
  const p = value as Partial<ServerpanelInstallProgress>
  return (
    p.installId === installId &&
    (p.phase === 'downloading' || p.phase === 'verifying') &&
    typeof p.done === 'number' &&
    typeof p.total === 'number'
  )
}

/**
 * Subscribe to the progress of the attempt `installId` names, and to nothing
 * else on the socket. Returns the unsubscribe, which the call's own settlement
 * ends — an install's progress is alive exactly as long as its request.
 */
export function subscribeInstallProgress(
  source: InstallProgressSource,
  installId: string,
  report: (progress: ServerpanelInstallProgress) => void,
): () => void {
  return source.subscribe('serverpanel.installProgress', (params: unknown) => {
    if (isInstallProgress(params, installId)) report(params)
  })
}
