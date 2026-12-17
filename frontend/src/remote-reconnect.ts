import { createSignal } from 'solid-js'
import { log } from './log'
import { showToast } from './ui/toast'
import { t } from './i18n/locale-model'

interface RemoteReconnectSourceTarget {
  readonly title: string
  readonly sessionId: string
  readonly terminal: {
    readonly backendPaneId: string
    reconnectRemoteBridge(sessionId: string): Promise<void>
  }
}

interface RemoteReconnectActionTarget {
  readonly id: string
  readonly sessionId: string
  readonly title: string
  readonly pending: () => boolean
  run(): string | void
}

/** Localized refusal sentence shown when a remote helper reconnect is attempted
 *  while another reconnect is already in progress. */
export function remoteReconnectBusyMessage(): string {
  return t('processes.remoteBusy', 'A remote helper reconnect is already in progress.')
}

/** Shared busy state and target builder for Settings -> Processes and
 *  Quick Connect. Both surfaces read the same pending signal so Settings
 *  disables its buttons and Quick Connect refuses cleanly while a launch is
 *  in flight. */
export function createRemoteReconnectTargets(deps: {
  isOnline: () => boolean
  targets: () => readonly RemoteReconnectSourceTarget[]
  revision: () => number
}): () => RemoteReconnectActionTarget[] {
  const [pending, setPending] = createSignal(false)
  return () => {
    deps.revision()
    if (!deps.isOnline()) return []
    return deps.targets().map(({ title, terminal, sessionId }) => ({
      id: terminal.backendPaneId,
      sessionId,
      title,
      pending,
      run: () => {
        if (pending()) return remoteReconnectBusyMessage()
        setPending(true)
        void terminal
          .reconnectRemoteBridge(sessionId)
          .catch((error: unknown) => {
            log.warn('nocx: remote helper reconnect failed', { error })
            showToast({
              message: t(
                'processes.remoteFailed',
                'Could not reconnect to the existing remote session.',
              ),
              level: 'danger',
            })
          })
          .finally(() => setPending(false))
      },
    }))
  }
}
