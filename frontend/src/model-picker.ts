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
  /** The models this agent offers. `refresh` asks for a fresh catalogue — the
   *  popover is opened BY a person, so opening it is the moment to see what pi
   *  offers now, and the footer's refresh repeats that on demand. A failure is
   *  told IN PLACE: a picker that navigates away on an error takes the person's
   *  context with it (ALX-2605). */
  load: (refresh: boolean) => Promise<ReadonlyArray<ComposerModel>>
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
  private readonly refreshButton: HTMLButtonElement
  private options: ModelPickerOptions | null = null
  private models: ReadonlyArray<ComposerModel> = []
  private rows: FloatingPanelRow[] = []
  private current: string | null = null
  private cursor = -1
  private revision = 0
  private loading = false
  private error = ''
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
    this.refreshButton = createButton({
      label: '',
      size: 'sm',
      variant: 'ghost',
      onClick: () => void this.load(true),
    })
    this.refreshButton.dataset.control = 'refresh-models'
    this.footer.append(this.status, this.refreshButton, this.settingsButton)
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
    this.search.value = ''
    this.cursor = -1
    // `load` draws the panel before its first await, so the field exists by the
    // time this runs and the person can filter while the catalogue is read.
    const loading = this.load(true)
    this.search.focus()
    await loading
  }

  /** Ask for the catalogue and draw it. `refresh` is the difference between
   *  reading what the backend already answered and asking pi again; opening the
   *  popover asks, because a person opening it is looking at what pi offers now.
   */
  private async load(refresh: boolean): Promise<void> {
    const options = this.options
    if (!options) return
    const revision = ++this.revision
    this.loading = true
    this.error = ''
    this.render()
    try {
      const models = await options.load(refresh)
      if (revision !== this.revision) return
      this.models = Array.isArray(models) ? models : []
      this.error = ''
    } catch (error) {
      if (revision !== this.revision) return
      this.models = []
      this.error = error instanceof Error ? error.message : String(error)
    } finally {
      if (revision === this.revision) {
        this.loading = false
        this.render()
      }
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
    this.refreshButton.textContent = t('editor.model.refresh', 'Refresh models')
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
      : this.error !== ''
        ? this.error
        : this.models.length === 0
          ? t('editor.model.none', 'This agent offers no models yet')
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
