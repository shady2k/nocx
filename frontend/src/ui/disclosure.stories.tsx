import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { createDisclosure } from './disclosure'

function DisclosurePreview(props: {
  kind: 'reasoning' | 'tool-result'
  summary: string
  expanded: boolean
  text: string
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const disclosure = createDisclosure({
      kind: props.kind,
      summary: props.summary,
      expanded: props.expanded,
    })
    disclosure.set(props.text)
    host.replaceChildren(disclosure.el)
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}
const meta = {
  title: 'UI/Disclosure',
  component: DisclosurePreview,
  args: { kind: 'reasoning', summary: 'Reasoning', expanded: false, text: 'Consider the result.' },
  argTypes: {
    kind: { control: 'select', options: ['reasoning', 'tool-result'] },
    summary: { control: 'text' },
    expanded: { control: 'boolean' },
    text: { control: 'text' },
  },
} satisfies Meta<typeof DisclosurePreview>
export default meta
type Story = StoryObj<typeof meta>
export const Closed: Story = {}
export const OpenReasoning: Story = { args: { expanded: true } }
export const ToolResult: Story = {
  args: {
    kind: 'tool-result',
    summary: 'Tool result',
    expanded: true,
    text: 'Output line\n'.repeat(40),
  },
}
