import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { createMeta } from './meta'

function MetaPreview(props: {
  text: string
  tone: 'muted' | 'dim' | 'danger' | 'accent'
  size: 'sm' | 'terminal'
  duration: boolean
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    host.replaceChildren(
      createMeta([props.text], {
        tone: props.tone,
        size: props.size,
        column: props.duration ? 'duration' : undefined,
      }),
    )
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}
const meta = {
  title: 'UI/Meta',
  component: MetaPreview,
  args: { text: 'Finished', tone: 'muted', size: 'terminal', duration: false },
  argTypes: {
    text: { control: 'text' },
    tone: { control: 'select', options: ['muted', 'dim', 'danger', 'accent'] },
    size: { control: 'select', options: ['sm', 'terminal'] },
    duration: { control: 'boolean' },
  },
} satisfies Meta<typeof MetaPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Command: Story = { args: { text: 'npm test' } }
export const Duration: Story = { args: { text: '1.2s', duration: true } }
export const Status: Story = { args: { text: 'Failed', tone: 'danger' } }
