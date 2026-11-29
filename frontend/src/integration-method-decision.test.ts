import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  decideIntegrationMethod,
  trustAndDecideIntegrationMethod,
} from './integration-method-decision'
import { HelperConsentAskQueue, type HelperConsentAskRequest } from './host-key-controller'
import { RpcError } from './dispatcher'
import { setActiveLocale } from './i18n/locale-model'

const evidence = { host: 'host.example:22', fingerprint: 'SHA256:abc', hostKey: null }
const note = `The method is in force for this host, but the host’s method was not saved. After a restart, nocx will use the previously saved method (or Auto if none) and any permission already saved for this machine.`

function setup() {
  let active: HelperConsentAskRequest | null = null
  const helperConsentAsks = new HelperConsentAskQueue((request) => {
    active = request
  })
  const answer = helperConsentAsks.request(evidence, new AbortController().signal)
  const request = active!
  const queuedAnswer = helperConsentAsks.request(evidence, new AbortController().signal)
  const setHelperConsentAskBusy = vi.fn()
  const showToast = vi.fn()
  return {
    helperConsentAsks,
    answer,
    queuedAnswer,
    request,
    setHelperConsentAskBusy,
    showToast,
    active: () => active,
  }
}

describe('decideIntegrationMethod', () => {
  afterEach(() => setActiveLocale('en'))

  it('explains the previously saved method and permission after restart in Russian', async () => {
    setActiveLocale('ru')
    const state = setup()
    const setIntegrationMethod = vi.fn().mockResolvedValue({
      ...evidence,
      method: 'script',
      hostRecordSaved: false,
      helperConsentSaved: false,
    })
    await decideIntegrationMethod(state.request, 'script', {
      ...state,
      profileClient: { setIntegrationMethod },
    })
    expect(await state.answer).toEqual({
      method: 'script',
      note: 'Метод действует для этой машины, но он не сохранён. После перезапуска nocx использует ранее сохранённый метод (или Auto, если его нет) и ранее сохранённое разрешение для этой машины.',
    })
  })

  for (const hostRecordSaved of [false, true]) {
    it(`settles active and queued asks when hostRecordSaved is ${hostRecordSaved}`, async () => {
      const state = setup()
      const setIntegrationMethod = vi.fn().mockResolvedValue({
        ...evidence,
        method: 'script',
        hostRecordSaved,
        helperConsentSaved: false,
      })
      await decideIntegrationMethod(state.request, 'script', {
        ...state,
        profileClient: { setIntegrationMethod },
      })
      const expected = { method: 'script', note: hostRecordSaved ? undefined : note }
      expect(await state.answer).toEqual(expected)
      expect(await state.queuedAnswer).toEqual(expected)
      expect(state.request.settled).toBe(true)
      expect(state.active()).toBeNull()
      expect(setIntegrationMethod).toHaveBeenCalledWith(
        evidence.fingerprint,
        'script',
        evidence.host,
      )
      expect(state.setHelperConsentAskBusy.mock.calls).toEqual([[true], [false]])
      expect(state.showToast).not.toHaveBeenCalled()
    })
  }

  it('reports durable helper consent separately from a mode that was not saved', async () => {
    const state = setup()
    const setIntegrationMethod = vi.fn().mockResolvedValue({
      ...evidence,
      method: 'helper',
      hostRecordSaved: false,
      helperConsentSaved: true,
    })
    await decideIntegrationMethod(state.request, 'helper', {
      ...state,
      profileClient: { setIntegrationMethod },
    })
    const expected = {
      method: 'helper',
      note: 'The helper method is in force for this host, but the host’s method was not saved. Permission to deploy the helper was saved and can be reused after a restart without asking again.',
    }
    expect(await state.answer).toEqual(expected)
    expect(await state.queuedAnswer).toEqual(expected)
    expect(state.showToast).not.toHaveBeenCalled()
  })

  it('leaves the ask open and clears busy on any RPC failure without exposing RPC text', async () => {
    const state = setup()
    const setIntegrationMethod = vi
      .fn()
      .mockRejectedValue(new RpcError('private RPC details', -32603, { answerApplied: true }))
    await decideIntegrationMethod(state.request, 'helper', {
      ...state,
      profileClient: { setIntegrationMethod },
    })
    expect(state.request.settled).toBe(false)
    expect(state.active()).toBe(state.request)
    expect(state.setHelperConsentAskBusy.mock.calls).toEqual([[true], [false]])
    expect(state.showToast).toHaveBeenCalledExactlyOnceWith({
      level: 'danger',
      message: `Could not apply the integration method for ${evidence.host}. The choice was not saved.`,
      duration: 0,
    })
  })
})

// The combined answer (`nocx-oalo1.8.1`, the owner's decision of 2026-11-05 on
// `nocx-akyjc`): the same connect discovered an unknown host key and an
// unanswered method, so ONE gesture trusts the key and records the method.
// What this module owes is the ORDER — a retry that ran before both writes
// landed would raise the dialog again, which is the two-round cost the change
// exists to remove — and that a failure records nothing.
const combinedEvidence = {
  host: 'host.example:22',
  fingerprint: 'SHA256:abc',
  hostKey: {
    host: 'host.example:22',
    knownHostsHost: 'nocx-v1-route:22',
    algorithm: 'ssh-ed25519',
    fingerprint: 'SHA256:abc',
    key: 'a2V5',
    changed: false,
  },
}

function combinedSetup() {
  let active: HelperConsentAskRequest | null = null
  const helperConsentAsks = new HelperConsentAskQueue((request) => {
    active = request
  })
  const answer = helperConsentAsks.request(combinedEvidence, new AbortController().signal)
  const request = active!
  const queuedAnswer = helperConsentAsks.request(combinedEvidence, new AbortController().signal)
  return {
    helperConsentAsks,
    answer,
    queuedAnswer,
    request,
    setHelperConsentAskBusy: vi.fn(),
    showToast: vi.fn(),
    active: () => active,
  }
}

describe('trustAndDecideIntegrationMethod', () => {
  afterEach(() => setActiveLocale('en'))

  it('trusts the offered key BEFORE recording the method, and settles once with the answer', async () => {
    const state = combinedSetup()
    const order: string[] = []
    const trustHostKey = vi.fn(() => {
      order.push('trust')
      return Promise.resolve({ fingerprint: 'SHA256:abc' })
    })
    const setIntegrationMethod = vi.fn(() => {
      order.push('method')
      return Promise.resolve({
        fingerprint: 'SHA256:abc',
        method: 'script' as const,
        hostRecordSaved: true,
        helperConsentSaved: false,
      })
    })

    await trustAndDecideIntegrationMethod(state.request, 'script', {
      ...state,
      profileClient: { trustHostKey, setIntegrationMethod },
    })

    // The retried open reads both stores; either write after it would leave the
    // question standing and cost a second dialog round.
    expect(order).toEqual(['trust', 'method'])
    expect(trustHostKey).toHaveBeenCalledWith('nocx-v1-route:22', 'a2V5')
    expect(await state.answer).toEqual({ method: 'script', note: undefined })
    expect(await state.queuedAnswer).toEqual({ method: 'script', note: undefined })
    expect(state.request.settled).toBe(true)
    expect(state.active()).toBeNull()
    expect(state.showToast).not.toHaveBeenCalled()
  })

  it('records nothing and keeps the ask open when the key cannot be trusted', async () => {
    const state = combinedSetup()
    const trustHostKey = vi.fn().mockRejectedValue(new RpcError('private', -32603, {}))
    const setIntegrationMethod = vi.fn()

    await trustAndDecideIntegrationMethod(state.request, 'script', {
      ...state,
      profileClient: { trustHostKey, setIntegrationMethod },
    })

    // The key is the precondition: a method written over an untrusted key would
    // be an answer to a question the next open asks again.
    expect(setIntegrationMethod).not.toHaveBeenCalled()
    expect(state.request.settled).toBe(false)
    expect(state.active()).toBe(state.request)
    expect(state.setHelperConsentAskBusy.mock.calls).toEqual([[true], [false]])
    expect(state.showToast).toHaveBeenCalledExactlyOnceWith({
      level: 'danger',
      message: `Confirmation that the host key for ${combinedEvidence.host} was trusted did not arrive. The integration method was not saved.`,
      duration: 0,
    })
  })

  it('does not record a method after the ask is cancelled while trust is pending', async () => {
    const state = combinedSetup()
    let finishTrust!: (value: { fingerprint: string }) => void
    const trustHostKey = vi.fn(
      () =>
        new Promise<{ fingerprint: string }>((resolve) => {
          finishTrust = resolve
        }),
    )
    const setIntegrationMethod = vi.fn()
    const operation = trustAndDecideIntegrationMethod(state.request, 'helper', {
      ...state,
      profileClient: { trustHostKey, setIntegrationMethod },
    })
    state.helperConsentAsks.settle(state.request, null)
    expect(await state.answer).toBeNull()
    finishTrust({ fingerprint: 'SHA256:abc' })
    await operation
    expect(setIntegrationMethod).not.toHaveBeenCalled()
    expect(state.setHelperConsentAskBusy.mock.calls).toEqual([[true], [false]])
  })

  it('answers a method-only ask through the method path, because there is no key to trust', async () => {
    const state = setup()
    const trustHostKey = vi.fn()
    const setIntegrationMethod = vi.fn().mockResolvedValue({
      ...evidence,
      method: 'raw',
      hostRecordSaved: true,
      helperConsentSaved: false,
    })

    await trustAndDecideIntegrationMethod(state.request, 'raw', {
      ...state,
      profileClient: { trustHostKey, setIntegrationMethod },
    })

    expect(trustHostKey).not.toHaveBeenCalled()
    expect(await state.answer).toEqual({ method: 'raw', note: undefined })
    expect(state.request.settled).toBe(true)
  })
})
