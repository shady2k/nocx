import { createEffect, createSignal, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { CompletionDropdown, type CompletionRow } from './completion-dropdown'

const paths: CompletionRow[] = [
  {
    id: 'dir',
    displayText: 'reports/',
    source: 'path',
    kind: 'directory',
    matchRanges: [{ from: 0, to: 3 }],
  },
  {
    id: 'file',
    displayText: 'report.txt',
    source: 'path',
    kind: 'file',
    matchRanges: [{ from: 0, to: 3 }],
  },
]
const history: CompletionRow = {
  id: 'history',
  displayText: 'ls reports/',
  source: 'history',
  matchRanges: [{ from: 3, to: 6 }],
}

function CompletionPreview(props: {
  showHistory: boolean
  empty: boolean
  anchorLeft: number
  selectedIndex: number
  emptyMessage: string
}) {
  let host!: HTMLDivElement
  const [selected, setSelected] = createSignal(0)
  const [picked, setPicked] = createSignal('')
  const rows = () => (props.showHistory ? [...paths, history] : paths)
  createEffect(() => setSelected(props.selectedIndex))
  createEffect(() => {
    const dropdown = new CompletionDropdown({
      labels: {
        listbox: 'Command completions',
        source: (source) => (source === 'history' ? 'History' : 'Path'),
        kind: (kind) => (kind === 'directory' ? 'Directory' : kind === 'file' ? 'File' : undefined),
        groupHistory: 'History',
        footerHints: [
          '↵ to insert',
          'tab ↹ to cycle',
          '↑ ↓ to navigate',
          '→ to accept and continue',
          'esc to dismiss',
        ],
      },
      onHover: setSelected,
      onPick: (index) => setPicked(rows()[index].displayText),
    })
    dropdown.mount(host)
    createEffect(() => {
      if (props.empty) dropdown.showEmpty(props.emptyMessage, props.anchorLeft)
      else dropdown.show(rows(), Math.min(selected(), rows().length - 1), props.anchorLeft)
    })
    onCleanup(() => dropdown.destroy())
  })
  return (
    <div
      class="nocx-story-terminal"
      style={{ 'min-height': '300px', display: 'grid', 'align-content': 'end' }}
    >
      <div ref={host} style={{ position: 'relative' }}>
        <p role="status">{picked() || 'ls rep'}</p>
      </div>
    </div>
  )
}

const meta = {
  title: 'UI/CompletionDropdown',
  component: CompletionPreview,
  argTypes: {
    showHistory: { control: 'boolean' },
    empty: { control: 'boolean' },
    emptyMessage: { control: 'text' },
    anchorLeft: { control: { type: 'number', min: 0, max: 300 } },
    selectedIndex: { control: { type: 'number', min: 0, max: 2, step: 1 } },
  },
  args: {
    showHistory: true,
    empty: false,
    anchorLeft: 20,
    selectedIndex: 0,
    emptyMessage: 'No matching completions',
  },
} satisfies Meta<typeof CompletionPreview>

export default meta
type Story = StoryObj<typeof meta>

export const PathsAndHistory: Story = {}
export const PathsOnly: Story = { args: { showHistory: false } }
export const Empty: Story = { args: { empty: true } }
