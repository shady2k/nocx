// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from '@solidjs/testing-library'
import { createSignal } from 'solid-js'
import { Dispatcher } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import { setActiveLocale } from './i18n/locale-model'
import { ProfileClient } from './profiles'
import {
  ActionsQuickConnectProvider,
  QuickConnectController,
  createRemoteReconnectCommand,
} from './quick-connect'
import { createRemoteReconnectTargets } from './remote-reconnect'
import { SettingsComponent, type SettingsComponentHandle } from './settings'
import { clearToasts, toasts } from './ui/toast'

describe('shared remote helper reconnect busy state', () => {
  let qcContainer: HTMLDivElement
  let settingsContainer: HTMLDivElement

  beforeEach(() => {
    setActiveLocale('en')
    clearToasts()
    qcContainer = document.createElement('div')
    settingsContainer = document.createElement('div')
    document.body.append(qcContainer, settingsContainer)
  })

  afterEach(() => {
    cleanup()
    clearToasts()
    setActiveLocale('en')
    vi.restoreAllMocks()
    qcContainer.remove()
    settingsContainer.remove()
  })

  async function mountHarness() {
    let resolveA!: () => void
    let rejectA!: (error: Error) => void
    const reconnectA = vi.fn(
      () =>
        new Promise<void>((resolve, reject) => {
          resolveA = resolve
          rejectA = reject
        }),
    )
    const reconnectB = vi.fn(() => Promise.resolve())
    const [revision, setRevision] = createSignal(0)
    const targets = createRemoteReconnectTargets({
      isOnline: () => true,
      revision,
      targets: () => [
        {
          title: 'Host Alpha',
          sessionId: 'session-a',
          terminal: { backendPaneId: 'pane-a', reconnectRemoteBridge: reconnectA },
        },
        {
          title: 'Host Beta',
          sessionId: 'session-b',
          terminal: { backendPaneId: 'pane-b', reconnectRemoteBridge: reconnectB },
        },
      ],
    })

    const client = new ProfileClient(new Dispatcher(fixedEndpoint(9876)))
    vi.spyOn(client, 'describeSettings').mockResolvedValue({
      declarations: [
        {
          key: 'app.confirmQuit',
          section: 'Application',
          label: 'Confirm Quit',
          description: 'Show confirmation dialog before quitting',
          control: 'toggle',
          dataClass: 'publicConfig',
          default: true,
        },
      ],
      groups: [{ id: 'application', title: 'Application', order: 0 }],
      sectionGroups: { Application: 'application' },
    })
    vi.spyOn(client, 'getSnapshot').mockResolvedValue({
      values: {},
      overridden: [],
      revision: 0,
    })
    vi.spyOn(client, 'listProfiles').mockResolvedValue([])
    vi.spyOn(client, 'listGroups').mockResolvedValue([])
    vi.spyOn(client, 'listSSHAliases').mockResolvedValue({ aliases: [], unavailable: null })

    const settingsRef: { current: SettingsComponentHandle | null } = { current: null }
    render(
      () => (
        <SettingsComponent
          profileClient={client}
          remoteReconnectTargets={targets}
          ref={settingsRef}
        />
      ),
      { container: settingsContainer },
    )
    await settingsRef.current!.ready()
    settingsRef.current!.openPage('processes')
    await vi.waitFor(() => {
      expect(settingsContainer.querySelector('[data-reconnect-pane-id="pane-b"]')).not.toBeNull()
    })
    clearToasts()

    const ctrl = new QuickConnectController()
    const command = createRemoteReconnectCommand(targets)
    ctrl.mount(qcContainer, [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn(), undefined, undefined, () => [
        {
          id: command.id,
          label: command.label,
          detail: command.detail,
          kind: 'command',
          drill: command,
          run: vi.fn(),
        },
      ]),
    ])

    const input = () => qcContainer.querySelector<HTMLInputElement>('.quick-connect__search input')!
    const rows = () => Array.from(qcContainer.querySelectorAll<HTMLElement>('.quick-connect__item'))
    const typeQuery = (value: string) => {
      input().value = value
      input().dispatchEvent(new Event('input', { bubbles: true }))
    }
    const pressEnter = () => {
      input().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    }
    const buttonFor = (paneId: string) =>
      settingsContainer.querySelector<HTMLButtonElement>(`[data-reconnect-pane-id="${paneId}"]`)!

    return {
      ctrl,
      targets,
      setRevision,
      reconnectA,
      reconnectB,
      resolveA: () => resolveA(),
      rejectA: (err: Error) => rejectA(err),
      input,
      rows,
      typeQuery,
      pressEnter,
      buttonFor,
    }
  }

  it('shares busy state between Settings and Quick Connect and refuses B while A is pending', async () => {
    const h = await mountHarness()
    try {
      expect(h.buttonFor('pane-a').disabled).toBe(false)
      expect(h.buttonFor('pane-b').disabled).toBe(false)

      // Start A through Quick Connect.
      h.ctrl.showPalette()
      await vi.waitFor(() =>
        expect(
          h
            .rows()
            .map((r) => r.textContent)
            .join(' '),
        ).toContain('Reconnect remote helper'),
      )
      h.typeQuery('Reconnect remote helper')
      h.pressEnter()
      await vi.waitFor(() =>
        expect(
          h
            .rows()
            .map((r) => r.textContent)
            .join(' '),
        ).toContain('Host Alpha'),
      )
      h.typeQuery('Alpha')
      h.pressEnter()
      expect(h.reconnectA).toHaveBeenCalledWith('session-a')
      await vi.waitFor(() => expect(qcContainer.querySelector('dialog')?.open).toBe(false))

      // Settings disables both reconnect actions using the same shared signal.
      expect(h.buttonFor('pane-a').disabled).toBe(true)
      expect(h.buttonFor('pane-b').disabled).toBe(true)

      // Open Quick Connect again, drill to Beta, keep filter + focus, and select B while A is active.
      h.ctrl.showPalette()
      await vi.waitFor(() =>
        expect(
          h
            .rows()
            .map((r) => r.textContent)
            .join(' '),
        ).toContain('Reconnect remote helper'),
      )
      h.typeQuery('Reconnect remote helper')
      h.pressEnter()
      await vi.waitFor(() =>
        expect(
          h
            .rows()
            .map((r) => r.textContent)
            .join(' '),
        ).toContain('Host Beta'),
      )
      h.typeQuery('Beta')
      h.input().focus()
      h.rows()[0].dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true }))
      h.rows()[0].click()

      // B is not started, refusal is visible, palette stays open with filter and focus intact.
      expect(h.reconnectB).not.toHaveBeenCalled()
      expect(qcContainer.querySelector('dialog')?.open).toBe(true)
      expect(h.input().value).toBe('Beta')
      await vi.waitFor(() => expect(document.activeElement).toBe(h.input()))
      expect(qcContainer.querySelector('[role="alert"]')?.textContent ?? '').toContain(
        'A remote helper reconnect is already in progress.',
      )
      expect(toasts()).toHaveLength(0)

      // Complete A: Settings buttons re-enable and re-selecting B sends exactly one request.
      h.resolveA()
      await vi.waitFor(() => expect(h.buttonFor('pane-b').disabled).toBe(false))
      expect(h.buttonFor('pane-a').disabled).toBe(false)

      h.pressEnter()
      expect(h.reconnectB).toHaveBeenCalledTimes(1)
      expect(h.reconnectB).toHaveBeenCalledWith('session-b')
      await vi.waitFor(() => expect(qcContainer.querySelector('dialog')?.open).toBe(false))
    } finally {
      h.ctrl.destroy()
    }
  })

  it('renders the Russian busy refusal when started from Settings and recovers after A fails', async () => {
    setActiveLocale('ru')
    const h = await mountHarness()
    try {
      // Launch A from Settings -> Processes.
      h.buttonFor('pane-a').click()
      expect(h.reconnectA).toHaveBeenCalledOnce()
      expect(h.buttonFor('pane-b').disabled).toBe(true)

      // Select B in Quick Connect under Russian locale.
      h.ctrl.showPalette()
      await vi.waitFor(() =>
        expect(
          h
            .rows()
            .map((r) => r.textContent)
            .join(' '),
        ).toContain('Переподключить удалённый хелпер'),
      )
      h.typeQuery('Переподключить удалённый хелпер')
      h.pressEnter()
      await vi.waitFor(() =>
        expect(
          h
            .rows()
            .map((r) => r.textContent)
            .join(' '),
        ).toContain('Host Beta'),
      )
      h.typeQuery('Beta')
      h.pressEnter()

      expect(h.reconnectB).not.toHaveBeenCalled()
      expect(qcContainer.querySelector('dialog')?.open).toBe(true)
      expect(h.input().value).toBe('Beta')
      expect(qcContainer.querySelector('[role="alert"]')?.textContent ?? '').toContain(
        'Переподключение удалённого хелпера уже выполняется.',
      )

      // Reject A -> failure toast appears, shared pending clears, and B can then run once.
      h.rejectA(new Error('boom'))
      await vi.waitFor(() => expect(h.buttonFor('pane-b').disabled).toBe(false))
      expect(toasts().map((item) => item.message)).toContain(
        'Не удалось переподключиться к действующей удалённой сессии.',
      )

      h.pressEnter()
      expect(h.reconnectB).toHaveBeenCalledTimes(1)
      await vi.waitFor(() => expect(qcContainer.querySelector('dialog')?.open).toBe(false))
    } finally {
      h.ctrl.destroy()
    }
  })
})
