import { t } from './i18n/locale-model'
import { createButton } from './ui/button-element'
import { FloatingPanel, type FloatingPanelRow } from './ui/floating-panel'
import { CheckIcon, iconElement } from './ui/icons'
import { createTextFieldInput } from './ui/text-field'

export interface ComposerModel {
  id: string
  name: string
}

export interface ModelPickerOptions {
  load: () => Promise<ReadonlyArray<ComposerModel> | null>
  pick: (model: string) => Promise<void>
  openSettings: () => void
  reportError: (error: unknown) => void
}

export class ModelPicker {
  private readonly panel: FloatingPanel
  private readonly listId = `model-picker-${crypto.randomUUID()}`
  private readonly search = createTextFieldInput()
  private readonly header = document.createElement('div')
  private readonly footer = document.createElement('div')
  private readonly status = document.createElement('div')
  private readonly settingsButton: HTMLButtonElement
  private options: ModelPickerOptions | null = null
  private models: ReadonlyArray<ComposerModel> = []
  private rows: FloatingPanelRow[] = []
  private current: string | null = null
  private cursor = -1
  private revision = 0
  private loading = false
  private saving = false

  constructor(
    private readonly root: HTMLElement,
    private readonly chip: HTMLButtonElement,
  ) {
    this.panel = new FloatingPanel({
      variant: 'model',
      role: 'dialog',
      ariaLabel: '',
      dismissBoundary: chip,
      callbacks: {
        onPick: (index) => void this.pick(index),
        onDismiss: (reason) => this.close(reason === 'escape'),
      },
    })
    this.panel.mount(root)
    this.chip.setAttribute('aria-haspopup', 'dialog')
    this.chip.setAttribute('aria-expanded', 'false')
    this.header.className = 'ui-floating-panel__header'
    this.header.append(this.search)
    this.footer.className = 'ui-floating-panel__footer'
    this.status.setAttribute('role', 'status')
    this.settingsButton = createButton({
      label: '',
      size: 'sm',
      variant: 'ghost',
      onClick: () => {
        this.close()
        this.options?.openSettings()
      },
    })
    this.footer.append(this.status, this.settingsButton)
    this.search.setAttribute('role', 'combobox')
    this.search.setAttribute('aria-autocomplete', 'list')
    this.search.setAttribute('aria-expanded', 'true')
    this.search.setAttribute('aria-controls', this.listId)
    this.search.addEventListener('input', () => {
      this.cursor = -1
      this.render()
    })
    this.search.addEventListener('keydown', (event) => this.onKeydown(event))
  }

  configure(options: ModelPickerOptions): void {
    this.options = options
  }

  setCurrent(model: string | null): void {
    if (model === this.current) return
    this.current = model
    if (this.panel.isOpen) this.render()
  }

  async toggle(): Promise<void> {
    if (this.panel.isOpen) {
      this.close()
      return
    }
    if (!this.options) return
    const revision = ++this.revision
    this.models = []
    this.search.value = ''
    this.cursor = -1
    this.loading = true
    this.render()
    this.search.focus()
    try {
      const models = await this.options.load()
      if (revision !== this.revision) return
      if (models === null) {
        this.close()
        this.options.openSettings()
        return
      }
      this.models = models
      this.loading = false
      this.render()
    } catch (error) {
      if (revision !== this.revision) return
      this.close(true)
      this.options.reportError(error)
    }
  }

  close(focus = false): void {
    if (!this.panel.isOpen) return
    this.revision++
    this.panel.hide()
    this.chip.setAttribute('aria-expanded', 'false')
    if (focus) this.chip.focus()
  }

  destroy(): void {
    this.close()
    this.panel.destroy()
  }

  private render(): void {
    const filter = t('editor.model.filter', 'Filter models…')
    this.search.placeholder = filter
    this.search.setAttribute('aria-label', filter)
    this.panel.root.setAttribute('aria-label', t('editor.model.choose', 'Choose a model'))
    this.settingsButton.textContent = t('editor.model.settings', 'Assistant settings…')
    const query = this.search.value.trim().toLowerCase()
    const defaultName = t('roles.agentDefault', 'Agent default')
    const rows: FloatingPanelRow[] = []
    if (!this.loading && defaultName.toLowerCase().includes(query)) {
      rows.push(this.row('', defaultName))
    }
    const groups = new Map<string, ComposerModel[]>()
    for (const model of this.models) {
      if (!`${model.id} ${model.name}`.toLowerCase().includes(query)) continue
      const provider = model.id.includes('/') ? model.id.slice(0, model.id.indexOf('/')) : ''
      const group = groups.get(provider)
      if (group) group.push(model)
      else groups.set(provider, [model])
    }
    for (const [provider, models] of groups) {
      for (const model of models) {
        rows.push(this.row(model.id, model.name || model.id, provider || undefined))
      }
    }
    this.rows = rows
    this.status.textContent = this.loading
      ? t('editor.model.loading', 'Loading models…')
      : rows.length === 0
        ? t('editor.model.empty', 'No matching models')
        : ''
    this.status.hidden = this.status.textContent === ''
    this.chip.setAttribute('aria-expanded', 'true')
    this.panel.show({
      rows,
      selectedIndex: this.cursor,
      before: [this.header],
      after: [this.footer],
      anchorLeft: this.chip.getBoundingClientRect().left - this.root.getBoundingClientRect().left,
    })
    const list = this.panel.list
    if (!list) return
    list.id = this.listId
    this.search.removeAttribute('aria-activedescendant')
    const active = list.querySelector<HTMLElement>('[data-selected]')
    if (active) {
      active.id = `${this.listId}-active`
      this.search.setAttribute('aria-activedescendant', active.id)
    }
  }

  private row(id: string, name: string, group?: string): FloatingPanelRow {
    return {
      id,
      group,
      displayText: name,
      matchRanges: [],
      ...(id === this.current ? { checked: true, actions: [iconElement(CheckIcon)] } : {}),
    }
  }

  private async pick(index: number): Promise<void> {
    const row = this.rows[index]
    const options = this.options
    if (!row || !options || this.saving) return
    if (row.id === this.current) {
      this.close(true)
      return
    }
    this.saving = true
    const revision = this.revision
    try {
      await options.pick(row.id)
      if (revision === this.revision) this.close(true)
    } catch (error) {
      options.reportError(error)
    } finally {
      this.saving = false
    }
  }

  private onKeydown(event: KeyboardEvent): void {
    if (event.isComposing || this.rows.length === 0) return
    switch (event.key) {
      case 'ArrowDown':
        this.cursor = (this.cursor + 1) % this.rows.length
        break
      case 'ArrowUp':
        this.cursor = this.cursor <= 0 ? this.rows.length - 1 : this.cursor - 1
        break
      case 'Enter':
        void this.pick(Math.max(this.cursor, 0))
        event.preventDefault()
        return
      default:
        return
    }
    event.preventDefault()
    this.render()
    this.panel.list?.querySelector('[data-selected]')?.scrollIntoView?.({ block: 'nearest' })
  }
}
