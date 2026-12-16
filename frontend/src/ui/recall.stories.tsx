import { createEffect, createSignal, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
// eslint-disable-next-line no-restricted-imports -- Storybook mounts Recall at its consumer seam.
import { RecallOverlay, type RecallQuery, type RecallScope } from '../recall'
import { Button } from './button'
import { TextField } from './text-field'

type HistoryQuery = Awaited<ReturnType<RecallQuery>>
type HistoryEntry = HistoryQuery['entries'][number]

function RecallPreview(props: {
  scope: RecallScope
  source: HistoryQuery['source']
  empty: boolean
  coverage: boolean
}) {
  let host!: HTMLDivElement
  const [draft, setDraft] = createSignal('')
  let recall: RecallOverlay | undefined
  const open = () => {
    host.querySelector('textarea')?.focus()
    void recall?.open(props.scope)
  }

  createEffect(() => {
    const editor = host.querySelector('textarea')
    if (!editor) return
    const now = Date.now()
    const entries: HistoryEntry[] = props.empty
      ? []
      : ['git status --short', 'ls reports', 'pwd'].map((command, index) => {
          const endedAt = now - (index + 1) * 60_000
          return {
            command,
            id: String(index),
            cwd: '/work/project',
            host: 'staging.example.com',
            status: 'success',
            exitCode: 0,
            startedAt: endedAt - 350,
            endedAt,
            maskedCount: 0,
            maskedKinds: [],
          }
        })
    const source = props.source
    const coverage = props.coverage ? now - 7 * 86_400_000 : null
    const overlay = new RecallOverlay({
      query: (scope, text) =>
        Promise.resolve({
          scope,
          source,
          coverage,
          exhausted: true,
          entries: entries.filter((entry) => entry.command.includes(text ?? '')),
        }),
      editor: {
        getDoc: () => editor.value,
        getSelection: () => ({ from: editor.selectionStart, to: editor.selectionEnd }),
        getScrollTop: () => editor.scrollTop,
        setScrollTop: (top) => {
          editor.scrollTop = top
        },
        replaceDoc: (text, from = text.length, to = from) => {
          editor.value = text
          setDraft(text)
          editor.setSelectionRange(from, to)
        },
        focus: () => editor.focus(),
      },
    })
    recall = overlay
    overlay.mount(host)
    void overlay.open(props.scope)
    onCleanup(() => overlay.destroy())
  })

  return (
    <div
      class="nocx-story-terminal"
      style={{ 'min-height': '360px', display: 'grid', 'align-content': 'end' }}
    >
      <div ref={host} style={{ position: 'relative' }}>
        <TextField
          id="story-recall-command"
          multiline
          rows={1}
          ariaLabel="Demo command editor"
          value={draft()}
          onInput={setDraft}
          onKeyDown={(event) => {
            recall?.handleKey(event)
          }}
        />
        <Button onClick={open}>Open command history</Button>
      </div>
    </div>
  )
}

const meta = {
  title: 'UI/RecallPanel',
  component: RecallPreview,
  argTypes: {
    scope: { control: 'select', options: ['pane', 'directory', 'host', 'everywhere'] },
    source: { control: 'select', options: ['store', 'session', 'unavailable'] },
    empty: { control: 'boolean' },
    coverage: { control: 'boolean' },
  },
  args: { scope: 'directory', source: 'store', empty: false, coverage: true },
} satisfies Meta<typeof RecallPreview>

export default meta
type Story = StoryObj<typeof meta>

export const HistoryWithDetails: Story = {}
export const Empty: Story = { args: { scope: 'everywhere', empty: true, coverage: false } }
export const SessionOnly: Story = { args: { source: 'session' } }
export const StoreUnavailable: Story = { args: { source: 'unavailable', coverage: false } }
