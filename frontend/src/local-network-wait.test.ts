import { afterEach, describe, expect, it, vi } from 'vitest'
import { RpcError } from './dispatcher'
import { LocalNetworkWaitCancelled, retryLocalNetworkOpen } from './local-network-wait'

function pendingOpen(signal: AbortSignal): Promise<never> {
  return new Promise((_resolve, reject) => {
    signal.addEventListener(
      'abort',
      () => reject(new DOMException('The operation was aborted', 'AbortError')),
      { once: true },
    )
  })
}

describe('the budget for a restored LAN SSH tab', () => {
  const refusal = new RpcError('The host could not be reached on the local network.', -32016, {
    reason: 'local-network-unreachable',
  })

  afterEach(() => vi.useRealTimers())

  it('counts the time of an in-flight attempt and withdraws it at expiry', async () => {
    vi.useFakeTimers()
    const pane = new AbortController()
    const open = vi.fn(pendingOpen)
    const result = retryLocalNetworkOpen(refusal, pane.signal, open, vi.fn())
    const rejected = expect(result).rejects.toBe(refusal)
    await vi.advanceTimersByTimeAsync(1_000)
    expect(open).toHaveBeenCalledOnce()
    const signal = open.mock.calls[0][0]
    await vi.advanceTimersByTimeAsync(28_999)
    expect(signal.aborted).toBe(false)
    await vi.advanceTimersByTimeAsync(1)
    await rejected
    expect(signal.aborted).toBe(true)
    expect(open).toHaveBeenCalledOnce()
  })

  it('withdraws an in-flight attempt when the person cancels', async () => {
    vi.useFakeTimers()
    const pane = new AbortController()
    const open = vi.fn(pendingOpen)
    const show = vi.fn<(cancel: () => void) => void>()
    const result = retryLocalNetworkOpen(refusal, pane.signal, open, show)
    const rejected = expect(result).rejects.toBeInstanceOf(LocalNetworkWaitCancelled)
    await vi.advanceTimersByTimeAsync(1_000)
    show.mock.calls[0][0]()
    await rejected
    await vi.advanceTimersByTimeAsync(30_000)
    expect(open).toHaveBeenCalledOnce()
    expect(open.mock.calls[0][0].aborted).toBe(true)
  })

  it('ends on an ordinary refusal even if its prose mentions Local Network', async () => {
    vi.useFakeTimers()
    const ordinary = new RpcError('Local Network: port refused', -32603)
    const open = vi.fn().mockRejectedValue(ordinary)
    const result = retryLocalNetworkOpen(refusal, new AbortController().signal, open, vi.fn())
    const rejected = expect(result).rejects.toBe(ordinary)
    await vi.advanceTimersByTimeAsync(30_000)
    await rejected
    expect(open).toHaveBeenCalledOnce()
  })
})
