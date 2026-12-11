// @vitest-environment jsdom
/**
 * User-path tests for the remote footprint surface (nocx-mlm7 P10): mounted
 * through the REAL ConnectionsView, the page a person reaches, with a mocked
 * FootprintClient. What a user can do: see what nocx wrote on which host and
 * where, remove it from a host a saved connection reaches, and read plainly
 * that a host without one must be removed by hand (~/.nocx).
 */
import { describe, it, expect, vi, afterEach } from 'vitest'
import { cleanup, render, fireEvent } from '@solidjs/testing-library'
import { ConnectionsView } from './connections'
import { ProfileClient } from './profiles'
import { Dispatcher } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import { FootprintClient } from './footprint-client'
import type { ShellFootprintStatusResult } from './generated/shell.footprint.status'
import { clearToasts, toasts } from './ui'

function mockProfileClient(): ProfileClient {
  const pc = new ProfileClient(new Dispatcher(fixedEndpoint(9876)))
  vi.spyOn(pc, 'listProfiles').mockResolvedValue([])
  vi.spyOn(pc, 'listGroups').mockResolvedValue([])
  vi.spyOn(pc, 'sessionStatus').mockResolvedValue({ statuses: {} })
  vi.spyOn(pc, 'loadEffective').mockResolvedValue({ profiles: [] })
  vi.spyOn(pc, 'connectionTest').mockResolvedValue({ outcome: 'accepted' } as never)
  vi.spyOn(pc, 'trustHostKey').mockResolvedValue({ fingerprint: 'SHA256:abc' })
  return pc
}

const INSTALLED: ShellFootprintStatusResult = {
  destinations: [
    {
      identity: 'pi@192.0.2.93:22',
      generation: 'v10',
      path: '~/.nocx',
      protocolVersion: '1',
      scriptVersion: '0.6.0',
      lastObservedAt: '2026-08-05T10:00:00Z',
      removableProfileId: 'ssh:p1',
    },
    {
      identity: 'root@10.0.0.7:22',
      generation: 'v9',
      path: '~/.nocx',
      protocolVersion: '1',
      scriptVersion: '0.5.2',
      lastObservedAt: '2026-07-30T08:00:00Z',
      removableProfileId: null,
    },
  ],
}

const WITH_HELPER: ShellFootprintStatusResult = {
  destinations: [],
  helpers: [
    {
      identity: 'u@db01:22',
      fingerprint: 'SHA256:deadbeef',
      path: '~/.nocx/helper/1-linux-amd64-abc/',
      hash: 'abcdef0123456789',
      installedAt: '2026-08-10T09:00:00Z',
      removableProfileId: 'ssh:p1',
    },
  ],
}

const WITH_HELPER_NO_SAVED_CONNECTION: ShellFootprintStatusResult = {
  destinations: [],
  helpers: [
    {
      identity: 'root@10.0.0.7:22',
      fingerprint: 'SHA256:deadbeef',
      path: '~/.nocx/helper/1-linux-amd64-abc/',
      hash: 'abcdef0123456789',
      installedAt: '2026-08-10T09:00:00Z',
      removableProfileId: null,
    },
  ],
}

function mountWithFootprint(status: ShellFootprintStatusResult) {
  const client = mockProfileClient()
  const footprintClient = new FootprintClient(new Dispatcher(fixedEndpoint(9876)))
  const statusSpy = vi.spyOn(footprintClient, 'status').mockResolvedValue(status)
  const uninstallSpy = vi.spyOn(footprintClient, 'uninstall').mockResolvedValue({
    removed: ['integration/v10/nocx.zsh', 'manifest.json'],
    conflicts: ['integration/v10/nocx.bash'],
  })
  const helperUninstallSpy = vi
    .spyOn(footprintClient, 'helperUninstall')
    .mockResolvedValue({ removed: true })
  const helperPruneSpy = vi.spyOn(footprintClient, 'helperPrune').mockResolvedValue({
    removed: 11,
    busy: 0,
  })
  const container = document.body.appendChild(document.createElement('div'))
  render(
    () => (
      <ConnectionsView
        client={client}
        footprintClient={footprintClient}
        onConnect={() => undefined}
        onNavigateToSecrets={() => undefined}
      />
    ),
    { container },
  )
  return { container, statusSpy, uninstallSpy, helperUninstallSpy, helperPruneSpy }
}

afterEach(() => {
  clearToasts()
  vi.clearAllMocks()
  cleanup()
})

describe('remote footprint', () => {
  it('groups twelve helper copies and shell integration under one destination', async () => {
    const destination = { ...INSTALLED.destinations[0], scriptVersion: '' }
    const helpers = Array.from({ length: 12 }, (_, index) => {
      const hash = (47 - index).toString(16).padStart(64, 'a')
      return {
        ...WITH_HELPER.helpers![0],
        identity: destination.identity,
        hash,
        path: `/home/pi/.nocx/helper/${47 - index}-linux-amd64-${hash}`,
        installedAt: new Date(Date.UTC(2026, 11, 10 - index, 12)).toISOString(),
      }
    })
    const { container } = mountWithFootprint({ destinations: [destination], helpers })
    const section = container.querySelector('#remote-footprint')!
    await vi.waitFor(() => {
      expect(section.textContent).toContain('Helper v47')
    })
    expect(section.querySelectorAll('.ui-record-row')).toHaveLength(1)
    expect(section.textContent).toContain('(+11 old copies)')
    expect(section.textContent).toContain('Updated')
    expect(section.textContent).not.toContain('Scripts')
    expect(section.textContent).not.toContain(helpers[0].path)
    expect(section.textContent).not.toContain(helpers[0].hash)
    const disclosure = section.querySelector<HTMLButtonElement>('button[aria-expanded]')!
    fireEvent.click(disclosure)
    expect(section.textContent).toContain(helpers[0].path)
    expect(section.textContent).toContain(helpers[11].hash)
    expect(section.textContent).toContain('Protocol')
    expect(section.textContent).not.toContain('Scripts')
  })

  it('warns before cleaning and reloads the footprint with the action result', async () => {
    const current = { ...WITH_HELPER.helpers![0], path: '/home/pi/.nocx/helper/current' }
    const legacy = { ...current, path: '/home/pi/.nocx/helper/legacy' }
    const { container, helperPruneSpy, statusSpy } = mountWithFootprint({
      destinations: [],
      helpers: [current, legacy],
    })
    helperPruneSpy.mockResolvedValue({ removed: 1, busy: 0 })
    const button = () =>
      [...container.querySelectorAll('button')].find((item) => item.textContent === 'Clean old (1)')
    await vi.waitFor(() => expect(button()).toBeDefined())
    statusSpy.mockResolvedValue({ destinations: [], helpers: [current] })
    fireEvent.click(button()!)
    const cleanupDialog = () =>
      [...document.querySelectorAll('dialog')].find((item) =>
        item.textContent?.includes('shared with another machine'),
      )
    await vi.waitFor(() => expect(cleanupDialog()).toBeDefined())
    const dialog = cleanupDialog()!
    expect(helperPruneSpy).not.toHaveBeenCalled()
    const confirm = [...dialog.querySelectorAll('button')].find(
      (item) => item.textContent === 'Clean old copies',
    )!
    expect(confirm.dataset.variant).toBe('danger')
    expect(confirm.previousElementSibling?.textContent).toBe('Cancel')
    fireEvent.click(confirm)
    await vi.waitFor(() => {
      expect(helperPruneSpy).toHaveBeenCalledWith(
        current.removableProfileId,
        current.fingerprint,
        current.path,
      )
      expect(button()).toBeUndefined()
      expect(toasts().some((toast) => toast.message === 'Removed 1, busy 0')).toBe(true)
    })
  })

  it('shows a previous host key separately and never offers to uninstall it via the replacement', async () => {
    const current = WITH_HELPER.helpers![0]
    const previous = {
      ...current,
      fingerprint: 'SHA256:previous',
      path: '/old/home/.nocx/helper/3-linux-amd64-abc',
      installedAt: '2026-08-09T09:00:00Z',
      removableProfileId: null,
    }
    const { container, statusSpy, helperUninstallSpy } = mountWithFootprint({
      destinations: [],
      helpers: [current, previous],
    })
    const section = container.querySelector('#remote-footprint')!
    await vi.waitFor(() => {
      expect(section.textContent).toContain('Other SSH host keys recorded')
    })
    statusSpy.mockResolvedValueOnce({ destinations: [], helpers: [previous] })
    expect(section.querySelectorAll('.ui-record-row')).toHaveLength(1)
    expect(section.textContent).not.toContain('old copy')
    expect(section.textContent).not.toContain(previous.fingerprint)
    fireEvent.click(section.querySelector<HTMLButtonElement>('button[aria-expanded]')!)
    expect(section.textContent).toContain(current.fingerprint)
    expect(section.textContent).toContain(previous.fingerprint)
    expect(section.textContent).toContain('No saved connection trusts this SSH host key')
    fireEvent.click(section.querySelector<HTMLButtonElement>('button[data-tone="danger"]')!)
    await vi.waitFor(() => {
      const dialog = [...document.querySelectorAll('dialog')].find((item) =>
        item.textContent?.includes(current.fingerprint),
      )
      expect(dialog).toBeDefined()
    })
    const dialog = [...document.querySelectorAll('dialog')].find((item) =>
      item.textContent?.includes(current.fingerprint),
    )!
    fireEvent.click(
      [...dialog.querySelectorAll('button')].find((button) => button.textContent === 'Uninstall')!,
    )
    await vi.waitFor(() => {
      expect(helperUninstallSpy).toHaveBeenCalledWith(
        current.removableProfileId,
        current.fingerprint,
        current.path,
      )
      expect(section.textContent).toContain(previous.path)
      expect(section.textContent).not.toContain(current.fingerprint)
      expect(section.querySelector('button[data-tone="danger"]')).toBeNull()
    })
  })

  it('names what nocx wrote and where, and offers uninstall only where a saved connection exists', async () => {
    const { container } = mountWithFootprint(INSTALLED)

    await vi.waitFor(() => {
      expect(container.textContent).toContain('pi@192.0.2.93:22')
    })

    const text = container.textContent ?? ''
    // The installed destination shows generation, path, versions and when it
    // was last SEEN — the observation label, never a claim of what is there now.
    expect(text).toContain('v10')
    expect(text).not.toContain('~/.nocx')
    fireEvent.click(
      container.querySelector<HTMLButtonElement>('button[aria-label="pi@192.0.2.93:22"]')!,
    )
    expect(container.textContent).toContain('~/.nocx')
    expect(container.textContent).toContain('Protocol')
    expect(container.textContent).toContain('0.6.0')
    expect(container.textContent).toContain('Last seen')

    // One Uninstall button: for the destination a saved connection resolves
    // to. The direct-host destination has no button — absence of the saved
    // connection IS the explanation.
    const uninstallButtons = container.querySelectorAll(
      '#remote-footprint button[data-tone="danger"]',
    )
    expect(uninstallButtons.length).toBe(1)
    expect(text).toContain('Manual removal only')
    expect(text).toContain('root@10.0.0.7:22')
  })

  it('removes through the saved connection after confirmation and reports removed and conflicts', async () => {
    const { container, statusSpy, uninstallSpy } = mountWithFootprint(INSTALLED)

    await vi.waitFor(() => {
      expect(container.textContent).toContain('pi@192.0.2.93:22')
    })

    // The user asks to remove the host's integration.
    const uninstallButton = container.querySelector<HTMLButtonElement>(
      '#remote-footprint button[data-tone="danger"]',
    )!
    fireEvent.click(uninstallButton)

    // The confirmation dialog names the destination and the boundary. The
    // page renders its other dialogs (quick connect, import) closed but
    // present, so the confirm is found by its message, not by being first.
    await vi.waitFor(() => {
      expect(
        [...document.querySelectorAll('dialog')].some((d) =>
          d.textContent?.includes('Only manifest-owned, unmodified files are removed'),
        ),
      ).toBe(true)
    })
    const dialog = [...document.querySelectorAll('dialog')].find((d) =>
      d.textContent?.includes('Only manifest-owned, unmodified files are removed'),
    )!
    expect(dialog.textContent).toContain('pi@192.0.2.93:22')

    // Confirming drives the uninstall through the saved connection.
    const confirm = [...dialog.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Uninstall'),
    )!
    fireEvent.click(confirm)

    await vi.waitFor(() => {
      expect(uninstallSpy).toHaveBeenCalledWith('ssh:p1')
    })

    // The outcome is reported: removed AND conflicts (a conflict is
    // information the user acts on, never swallowed), then the surface
    // refreshes to what remains.
    await vi.waitFor(() => {
      expect(
        toasts().some((t) => t.message.includes('Removed 2 file(s) from pi@192.0.2.93:22')),
      ).toBe(true)
    })
    expect(
      toasts().some((t) => t.level === 'warning' && t.message.includes('1 modified file(s) kept')),
    ).toBe(true)
    await vi.waitFor(() => {
      expect(statusSpy).toHaveBeenCalledTimes(2)
    })
  })

  it('says so when nothing has ever been installed', async () => {
    const { container } = mountWithFootprint({ destinations: [] })

    await vi.waitFor(() => {
      expect(container.textContent).toContain('Nothing installed')
    })
    expect(container.textContent).toContain(
      'nocx has not observed shell integration or a helper installation on any host',
    )
  })

  it('lists the installed helper and offers to remove it where a saved connection exists', async () => {
    const { container } = mountWithFootprint(WITH_HELPER)

    await vi.waitFor(() => {
      expect(container.textContent).toContain('u@db01:22')
    })
    const text = container.textContent ?? ''
    expect(text).toContain('Helper v1')
    expect(text).not.toContain('~/.nocx/helper/')
    fireEvent.click(container.querySelector<HTMLButtonElement>('button[aria-label="u@db01:22"]')!)
    expect(container.textContent).toContain('~/.nocx/helper/')
    expect(container.textContent).toContain('abcdef0123456789')
    // A saved connection resolves to this machine, so the row offers the
    // uninstall action — an action that is valid from the state the user
    // is in (AGENTS.md rule 1).
    const uninstallButtons = container.querySelectorAll(
      '#remote-footprint button[data-tone="danger"]',
    )
    expect(uninstallButtons.length).toBe(1)
  })

  it('removes the helper through the saved connection after confirmation, stating what stays', async () => {
    const { container, statusSpy, helperUninstallSpy } = mountWithFootprint(WITH_HELPER)

    await vi.waitFor(() => {
      expect(container.textContent).toContain('u@db01:22')
    })

    // The next status read (after the uninstall) answers an empty helper
    // list — the observation was forgotten on the backend.
    statusSpy.mockResolvedValueOnce({ destinations: [], helpers: [] })

    const uninstallButton = container.querySelector<HTMLButtonElement>(
      '#remote-footprint button[data-tone="danger"]',
    )!
    fireEvent.click(uninstallButton)

    // The confirmation names the boundary AND the consent decision: the
    // whole helper tree is removed, every live helper-hosted session ends,
    // and consent for this machine is revoked.
    await vi.waitFor(() => {
      expect(
        [...document.querySelectorAll('dialog')].some((d) =>
          d.textContent?.includes('consent for this machine is revoked'),
        ),
      ).toBe(true)
    })
    const dialog = [...document.querySelectorAll('dialog')].find((d) =>
      d.textContent?.includes('consent for this machine is revoked'),
    )!
    expect(dialog.textContent).toContain('u@db01:22')

    const confirm = [...dialog.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Uninstall'),
    )!
    fireEvent.click(confirm)

    await vi.waitFor(() => {
      expect(helperUninstallSpy).toHaveBeenCalledWith(
        'ssh:p1',
        'SHA256:deadbeef',
        '~/.nocx/helper/1-linux-amd64-abc/',
      )
    })
    await vi.waitFor(() => {
      expect(toasts().some((t) => t.message.includes('Removed the helper from u@db01:22'))).toBe(
        true,
      )
    })
    // The surface refreshes to what remains — the row is gone from the
    // product, which is the acceptance criterion: a user can remove the
    // helper from a host, and the screen stops advertising it.
    await vi.waitFor(() => {
      expect(container.textContent).not.toContain('u@db01:22')
    })
    expect(statusSpy).toHaveBeenCalledTimes(2)
  })

  it('says plainly when no saved connection can remove the helper', async () => {
    const { container } = mountWithFootprint(WITH_HELPER_NO_SAVED_CONNECTION)

    await vi.waitFor(() => {
      expect(container.textContent).toContain('root@10.0.0.7:22')
    })
    const text = container.textContent ?? ''
    expect(text).toContain('Manual removal only')
    const uninstallButtons = container.querySelectorAll(
      '#remote-footprint button[data-tone="danger"]',
    )
    expect(uninstallButtons.length).toBe(0)
  })
})
