/**
 * ShellContextBar — C4b compact context bar above the terminal stream
 * (nocx-zdme4.3).
 *
 * Separates live statuses (`Git`, `Ports`) on the left of a quiet hairline
 * divider from tool buttons (`Files`, `Vault`, `API`) on the right.
 * Clicking a status pill or `Files` toggles that inspector view on the right;
 * `Vault` and `API` invoke their existing shell actions.
 */

import { Show, createSignal, onCleanup, onMount } from 'solid-js'
import { ContextMenu } from './ui/context-menu'
import { IconButton } from './ui/icon-button'
import { MoreIcon, ActivityIcon } from './ui/icons'
import { render } from 'solid-js/web'
import { Button } from './ui/button'
import { GitBranchIcon, PlugIcon, FolderIcon, LockIcon, GlobeIcon } from './ui/icons'
import { t } from './i18n/locale-model'

export interface ShellContextBarProps {
  visible: () => boolean
  activeInspectorView: () => string | null
  gitLabel?: () => string | null
  portsCount?: () => number | null
  onToggleInspector: (viewId: 'git' | 'ports' | 'files') => void
  onOpenVault: () => void
  onOpenApi: () => void
  onOpenServices: () => void
}

export function ShellContextBar(props: ShellContextBarProps) {
  let bar!: HTMLDivElement
  const [width, setWidth] = createSignal(Infinity)
  const [anchor, setAnchor] = createSignal<HTMLElement>()
  const items = () => [
    ...(width() < 600
      ? [
          {
            id: 'services',
            icon: ActivityIcon,
            label: t('rail.server.module.services.title', 'Services'),
            onSelect: () => props.onOpenServices(),
          },
        ]
      : []),
    ...(width() < 500
      ? [
          {
            id: 'api',
            icon: GlobeIcon,
            label: t('contextBar.api', 'API'),
            onSelect: () => props.onOpenApi(),
          },
        ]
      : []),
    ...(width() < 410
      ? [
          {
            id: 'vault',
            icon: LockIcon,
            label: t('contextBar.vault', 'Vault'),
            onSelect: () => props.onOpenVault(),
          },
        ]
      : []),
  ]
  onMount(() => {
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(([entry]) => setWidth(entry.contentRect.width))
    observer.observe(bar)
    onCleanup(() => observer.disconnect())
  })
  const isGitActive = () => props.activeInspectorView() === 'git'
  const isPortsActive = () => props.activeInspectorView() === 'ports'
  const isFilesActive = () => props.activeInspectorView() === 'files'

  const gitText = () => {
    const label = props.gitLabel?.()
    if (label && label.trim().length > 0) return label
    return t('contextBar.git', 'Git')
  }

  const portsText = () => {
    const n = props.portsCount?.()
    if (typeof n === 'number' && n > 0) {
      return `${n} ${t('contextBar.ports', 'Ports')}`
    }
    return t('contextBar.ports', 'Ports')
  }

  return (
    <div
      ref={bar}
      id="shell-context-bar"
      class="shell-context-bar"
      role="toolbar"
      aria-label={t('contextBar.aria', 'Workspace context and tools')}
      hidden={!props.visible()}
    >
      <div class="shell-context-bar__group" data-group="status">
        <Button
          variant="chip"
          size="sm"
          selected={isGitActive()}
          aria-pressed={isGitActive()}
          onClick={() => props.onToggleInspector('git')}
        >
          <GitBranchIcon />
          <span>{gitText()}</span>
        </Button>
        <Button
          variant="chip"
          size="sm"
          selected={isPortsActive()}
          aria-pressed={isPortsActive()}
          onClick={() => props.onToggleInspector('ports')}
        >
          <PlugIcon />
          <span>{portsText()}</span>
        </Button>
      </div>

      <span class="shell-context-bar__divider" aria-hidden="true" />

      <div class="shell-context-bar__group" data-group="tools">
        <Show when={width() >= 600}>
          <Button variant="ghost" size="sm" onClick={() => props.onOpenServices()}>
            <ActivityIcon />
            <span>{t('rail.server.module.services.title', 'Services')}</span>
          </Button>
        </Show>
        <Button
          variant="ghost"
          size="sm"
          selected={isFilesActive()}
          aria-pressed={isFilesActive()}
          onClick={() => props.onToggleInspector('files')}
        >
          <FolderIcon />
          <span>{t('contextBar.files', 'Files')}</span>
        </Button>
        <Show when={width() >= 410}>
          <Button variant="ghost" size="sm" onClick={() => props.onOpenVault()}>
            <LockIcon />
            <span>{t('contextBar.vault', 'Vault')}</span>
          </Button>
        </Show>
        <Show when={width() >= 500}>
          <Button variant="ghost" size="sm" onClick={() => props.onOpenApi()}>
            <GlobeIcon />
            <span>{t('contextBar.api', 'API')}</span>
          </Button>
        </Show>
        <Show when={items().length > 0}>
          <IconButton
            ariaLabel={t('tabs.more.aria', 'More')}
            aria-haspopup="menu"
            aria-expanded={Boolean(anchor())}
            onClick={(event: MouseEvent) => {
              if (event.currentTarget instanceof HTMLElement)
                setAnchor(anchor() ? undefined : event.currentTarget)
            }}
          >
            <MoreIcon />
          </IconButton>
        </Show>
        <Show when={anchor()}>
          {(opener) => (
            <ContextMenu
              open
              anchor={opener()}
              align="end"
              x={opener().getBoundingClientRect().right}
              y={opener().getBoundingClientRect().bottom}
              items={items()}
              onClose={() => setAnchor(undefined)}
            />
          )}
        </Show>
      </div>
    </div>
  )
}

export function mountShellContextBar(host: HTMLElement, props: ShellContextBarProps): () => void {
  return render(() => <ShellContextBar {...props} />, host)
}
