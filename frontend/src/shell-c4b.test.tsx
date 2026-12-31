// @vitest-environment jsdom
import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, fireEvent } from '@solidjs/testing-library'
import { CatalogSidebar } from './catalog-sidebar'
import { ShellContextBar } from './shell-context-bar'
import { createShellLayoutController } from './shell-layout'
import { mountSidebar } from './sidebar'
import type { SSHProfile } from './profiles'

function makeProfile(id: string, name: string, host: string, user = 'ops'): SSHProfile {
  return {
    id,
    name,
    type: 'ssh',
    options: { host, user, port: 22 },
  }
}

describe('C4b shell components (nocx-zdme4.3)', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('renders SSH and Favorites in CatalogSidebar without duplicating open sessions', () => {
    const layout = createShellLayoutController()
    layout.setCatalogOpen(true)
    const onOpenProfile = vi.fn()
    const onManageConnections = vi.fn()
    const profiles = [
      makeProfile('p1', 'prod-eu-1', 'prod.example.com'),
      makeProfile('p2', 'stage', 'stage.example.com'),
    ]

    const view = render(() => (
      <CatalogSidebar
        layout={layout}
        profiles={() => profiles}
        onOpenProfile={onOpenProfile}
        onManageConnections={onManageConnections}
      />
    ))

    expect(view.container.querySelectorAll('#catalog-sidebar')).toHaveLength(0)
    expect(view.getByText('2 hosts')).toBeTruthy()
    const single = render(() => (
      <CatalogSidebar
        layout={layout}
        profiles={() => [profiles[0]]}
        onOpenProfile={onOpenProfile}
        onManageConnections={onManageConnections}
      />
    ))
    expect(single.getByText('1 host')).toBeTruthy()
    expect(view.getByLabelText('SSH')).toBeTruthy()
    expect(view.getByLabelText('Favorites')).toBeTruthy()
    expect(view.queryByText('Sessions')).toBeNull()
    expect(view.getByText('prod-eu-1')).toBeTruthy()

    fireEvent.click(view.getByText('prod-eu-1'))
    expect(onOpenProfile).toHaveBeenCalledWith(profiles[0])
  })

  it('separates live statuses (Git, Ports) from tools (Files, Vault, API) in ShellContextBar', () => {
    const onToggleInspector = vi.fn()
    const onOpenVault = vi.fn()
    const onOpenApi = vi.fn()
    const onOpenServices = vi.fn()

    const view = render(() => (
      <ShellContextBar
        visible={() => true}
        activeInspectorView={() => 'git'}
        gitLabel={() => 'Git: main · 3'}
        portsCount={() => 2}
        onToggleInspector={onToggleInspector}
        onOpenVault={onOpenVault}
        onOpenApi={onOpenApi}
        onOpenServices={onOpenServices}
      />
    ))

    const statusGroup = view.container.querySelector('[data-group="status"]')
    const toolsGroup = view.container.querySelector('[data-group="tools"]')
    const divider = view.container.querySelector('.shell-context-bar__divider')
    expect(statusGroup?.textContent).toContain('Git: main · 3')
    expect(statusGroup?.textContent).toContain('2 Ports')
    expect(divider).toBeTruthy()
    expect(statusGroup?.querySelector('button')?.getAttribute('aria-selected')).toBe('true')
    expect(toolsGroup?.textContent).toContain('Files')
    expect(toolsGroup?.textContent).toContain('Vault')
    expect(toolsGroup?.textContent).toContain('API')

    fireEvent.click(view.getByRole('button', { name: 'Services' }))
    expect(onOpenServices).toHaveBeenCalledTimes(1)
    fireEvent.click(view.getByText('Files'))
    expect(onToggleInspector).toHaveBeenCalledWith('files')
    fireEvent.click(view.getByText('Vault'))
    expect(onOpenVault).toHaveBeenCalledTimes(1)
    fireEvent.click(view.getByText('API'))
    expect(onOpenApi).toHaveBeenCalledTimes(1)
  })

  it('mounts the inspector sidebar headless when no legacy activity bar is provided', () => {
    const panel = document.createElement('div')
    panel.id = 'sidebar'
    document.body.appendChild(panel)
    const save = vi.fn()
    const handle = mountSidebar(
      null,
      panel,
      [
        {
          id: 'files',
          title: () => 'Files',
          icon: 'FolderIcon',
          view: () => <div>Files panel</div>,
          order: 0,
        },
        {
          id: 'ports',
          title: () => 'Ports',
          icon: 'PlugIcon',
          view: () => <div>Ports panel</div>,
          order: 1,
        },
      ],
      [],
      { panel: { view: 'files', collapsed: true }, save },
    )

    try {
      expect(document.getElementById('activitybar')).toBeNull()
      expect(panel.classList.contains('collapsed')).toBe(true)
      expect(handle.isOpen()).toBe(false)

      handle.revealView('ports')
      expect(panel.classList.contains('collapsed')).toBe(false)
      expect(handle.isOpen()).toBe(true)
      expect(handle.activeViewId()).toBe('ports')
      expect(save).toHaveBeenCalledWith({ view: 'ports', collapsed: false })

      handle.toggleCollapsed()
      expect(panel.classList.contains('collapsed')).toBe(true)
      expect(handle.isOpen()).toBe(false)
      expect(save).toHaveBeenCalledWith({ view: 'ports', collapsed: true })
    } finally {
      handle.destroy()
      panel.remove()
    }
  })
})
