import { RpcError, rpcRefusalCause } from './dispatcher'
import type { OpenLocalNetwork } from './generated/open.localNetwork'

const localNetworkCode: OpenLocalNetwork['code'] = -32016
const waitBudgetMs = 30_000

export function isLocalNetworkUnreachable(err: unknown): err is RpcError {
  return (
    err instanceof RpcError &&
    err.code === localNetworkCode &&
    rpcRefusalCause<OpenLocalNetwork['data']['reason']>(err) === 'local-network-unreachable'
  )
}

export class LocalNetworkWaitCancelled extends Error {}

async function pause(ms: number, signal: AbortSignal): Promise<void> {
  signal.throwIfAborted()
  await new Promise<void>((resolve) => {
    const cancel = () => {
      clearTimeout(timer)
      resolve()
    }
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', cancel)
      resolve()
    }, ms)
    signal.addEventListener('abort', cancel, { once: true })
  })
  signal.throwIfAborted()
}

/** The retry budget begins at the first LAN refusal and includes subsequent RPCs. */
export async function retryLocalNetworkOpen<T>(
  firstRefusal: RpcError,
  paneSignal: AbortSignal,
  open: (signal: AbortSignal) => Promise<T>,
  showWaiting: (cancel: () => void) => void,
): Promise<T> {
  paneSignal.throwIfAborted()
  const attempt = new AbortController()
  const stopWithPane = () => attempt.abort(paneSignal.reason)
  const expire = () => attempt.abort(firstRefusal)
  const expiresAt = performance.now() + waitBudgetMs
  const expiry = setTimeout(expire, waitBudgetMs)
  paneSignal.addEventListener('abort', stopWithPane, { once: true })
  try {
    showWaiting(() => attempt.abort(new LocalNetworkWaitCancelled()))
    for (let delay = 1_000; ; delay = Math.min(delay * 2, 8_000)) {
      await pause(delay, attempt.signal)
      if (performance.now() >= expiresAt) expire()
      attempt.signal.throwIfAborted()
      try {
        return await open(attempt.signal)
      } catch (err) {
        attempt.signal.throwIfAborted()
        // The shared Operations row can withdraw an in-flight open too.
        if (err instanceof Error && err.name === 'AbortError') throw new LocalNetworkWaitCancelled()
        if (!isLocalNetworkUnreachable(err)) throw err
      }
    }
  } finally {
    clearTimeout(expiry)
    paneSignal.removeEventListener('abort', stopWithPane)
  }
}
