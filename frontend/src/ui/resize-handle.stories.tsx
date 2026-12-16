import { createEffect, createSignal } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { ResizeHandle } from './resize-handle'

function ResizePreview(props: {
  orientation: 'vertical' | 'horizontal'
  pane: 'before' | 'after'
  size: number
  step: number
}) {
  const [size, setSize] = createSignal(160)
  createEffect(() => setSize(props.size))
  const vertical = () => props.orientation === 'vertical'
  const measured = () => `${size()}px`
  const other = 'minmax(0, 1fr)'
  const tracks = () =>
    props.pane === 'before' ? `${measured()} 8px ${other}` : `${other} 8px ${measured()}`
  return (
    <div
      style={{
        display: 'grid',
        height: '360px',
        'max-width': '620px',
        'grid-template-columns': vertical() ? tracks() : '1fr',
        'grid-template-rows': vertical() ? '1fr' : tracks(),
      }}
    >
      <div class="nocx-story-terminal" style={{ 'min-height': '0' }}>
        Editor
      </div>
      <ResizeHandle
        ariaLabel="Resize editor and output"
        orientation={props.orientation}
        pane={props.pane}
        value={size()}
        min={80}
        max={260}
        step={props.step}
        onChange={setSize}
        onCommit={setSize}
      />
      <div class="nocx-story-terminal" style={{ 'min-height': '0' }}>
        Output
      </div>
    </div>
  )
}

const meta = {
  title: 'UI/ResizeHandle',
  component: ResizePreview,
  argTypes: {
    orientation: { control: 'select', options: ['vertical', 'horizontal'] },
    pane: { control: 'select', options: ['before', 'after'] },
    size: { control: { type: 'number', min: 80, max: 260 } },
    step: { control: { type: 'number', min: 1, max: 40 } },
  },
  args: { orientation: 'vertical', pane: 'before', size: 160, step: 16 },
} satisfies Meta<typeof ResizePreview>

export default meta
type Story = StoryObj<typeof meta>

export const Vertical: Story = {}
export const HorizontalAfter: Story = { args: { orientation: 'horizontal', pane: 'after' } }
