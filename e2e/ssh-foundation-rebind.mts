import type { LifecycleChanged } from '../frontend/src/generated/lifecycle.changed'
import type { PaneOpened } from '../frontend/src/generated/pane.opened'

type SessionIdentity = Pick<PaneOpened['open'], 'sessionId' | 'instanceId' | 'sessionEpoch'>

export type RebindFrame =
  | {
      method: 'pane.opened'
      params: { paneId: PaneOpened['paneId']; open: SessionIdentity }
    }
  | {
      method: 'lifecycle.changed'
      params: SessionIdentity & Pick<LifecycleChanged, 'lifecycle' | 'epoch'>
    }

/** The latest open for this pane must have a prompt of its own after the fault cursor. */
export function reboundPromptReady(
  frames: readonly RebindFrame[],
  cursor: number,
  paneId: string,
  renderedSessionId?: string | null,
): boolean {
  let opened: SessionIdentity | undefined
  let ready = false
  for (let index = cursor; index < frames.length; index++) {
    const frame = frames[index]
    if (frame.method === 'pane.opened') {
      if (frame.params.paneId === paneId) {
        opened = frame.params.open
        ready = false
      }
    } else if (
      opened &&
      frame.params.lifecycle === 'prompt_ready' &&
      frame.params.sessionId === opened.sessionId &&
      frame.params.instanceId === opened.instanceId &&
      frame.params.sessionEpoch === opened.sessionEpoch
    ) {
      ready = true
    }
  }
  return ready && (renderedSessionId === undefined || renderedSessionId === opened?.sessionId)
}
