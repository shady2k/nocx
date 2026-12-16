import { createEffect, createSignal, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { FloatingPanel, type FloatingPanelVariant } from './floating-panel'

function PanelPreview(props: {
  variant: FloatingPanelVariant
  anchor: 'editor' | 'viewport'
  anchorLeft: number
  wide: boolean
  empty: boolean
}) {
  let host!: HTMLDivElement
  let anchor!: HTMLDivElement
  const [selected, setSelected] = createSignal(0)
  const [picked, setPicked] = createSignal('')
  const rows = () => [
    {
      id: 'local',
      displayText: 'Local shell',
      matchRanges: [{ from: 0, to: 5 }],
      group: 'Sessions',
    },
    {
      id: 'remote',
      displayText: props.wide
        ? 'Staging SSH session for the regional build and deployment environment'
        : 'Staging SSH',
      matchRanges: [],
      group: 'Sessions',
    },
  ]
  createEffect(() => {
    const panel = new FloatingPanel({
      variant: props.variant,
      role: 'listbox',
      ariaLabel: 'Available sessions',
      anchor: props.anchor === 'viewport' ? () => anchor : undefined,
      callbacks: {
        onHover: setSelected,
        onPick: (index) => setPicked(rows()[index].displayText),
      },
    })
    panel.mount(host)
    createEffect(() => {
      if (props.empty) panel.showEmpty('No sessions available', props.anchorLeft)
      else panel.show({ rows: rows(), selectedIndex: selected(), anchorLeft: props.anchorLeft })
    })
    onCleanup(() => panel.destroy())
  })
  return (
    <div class="nocx-story-terminal" style={{ display: 'grid', 'align-content': 'end' }}>
      <div ref={anchor} style={{ position: 'relative' }}>
        <div ref={host} />
        <p role="status">{picked() || 'Choose a session'}</p>
      </div>
    </div>
  )
}

const meta = {
  title: 'UI/FloatingPanel',
  component: PanelPreview,
  argTypes: {
    variant: { control: 'select', options: ['completion', 'recall', 'secret', 'grant', 'model'] },
    anchor: { control: 'select', options: ['editor', 'viewport'] },
    anchorLeft: { control: { type: 'number', min: 0, max: 320 } },
    wide: { control: 'boolean' },
    empty: { control: 'boolean' },
  },
  args: { variant: 'completion', anchor: 'editor', anchorLeft: 16, wide: false, empty: false },
} satisfies Meta<typeof PanelPreview>

export default meta
type Story = StoryObj<typeof meta>

export const EditorAnchor: Story = {}
export const ViewportAnchor: Story = { args: { variant: 'secret', anchor: 'viewport' } }
export const WideContent: Story = { args: { variant: 'model', wide: true } }
export const Empty: Story = { args: { empty: true } }
