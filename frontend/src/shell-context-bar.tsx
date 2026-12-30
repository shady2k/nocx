/**
 * ShellContextBar — C4b compact context bar above the terminal stream
 * (nocx-zdme4.3).
 *
 * Separates live statuses (`Git`, `Ports`) on the left of a quiet hairline
 * divider from tool buttons (`Files`, `Vault`, `API`) on the right.
 * Clicking a status pill or `Files` toggles that inspector view on the right;
 * `Vault` and `API` invoke their existing shell actions.
 */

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
}

export function ShellContextBar(props: ShellContextBarProps) {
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
          aria-pressed={isGitActive()}
          data-active={isGitActive() ? 'true' : undefined}
          onClick={() => props.onToggleInspector('git')}
        >
          <GitBranchIcon />
          <span>{gitText()}</span>
        </Button>
        <Button
          variant="chip"
          size="sm"
          aria-pressed={isPortsActive()}
          data-active={isPortsActive() ? 'true' : undefined}
          onClick={() => props.onToggleInspector('ports')}
        >
          <PlugIcon />
          <span>{portsText()}</span>
        </Button>
      </div>

      <span class="shell-context-bar__divider" aria-hidden="true" />

      <div class="shell-context-bar__group" data-group="tools">
        <Button
          variant="ghost"
          size="sm"
          aria-pressed={isFilesActive()}
          data-active={isFilesActive() ? 'true' : undefined}
          onClick={() => props.onToggleInspector('files')}
        >
          <FolderIcon />
          <span>{t('contextBar.files', 'Files')}</span>
        </Button>
        <Button variant="ghost" size="sm" onClick={() => props.onOpenVault()}>
          <LockIcon />
          <span>{t('contextBar.vault', 'Vault')}</span>
        </Button>
        <Button variant="ghost" size="sm" onClick={() => props.onOpenApi()}>
          <GlobeIcon />
          <span>{t('contextBar.api', 'API')}</span>
        </Button>
      </div>
    </div>
  )
}

export function mountShellContextBar(host: HTMLElement, props: ShellContextBarProps): () => void {
  return render(() => <ShellContextBar {...props} />, host)
}
