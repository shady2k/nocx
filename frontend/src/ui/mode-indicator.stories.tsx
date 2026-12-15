import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { createModeIndicator, type ModeIndicatorMenuItem } from './mode-indicator'

const ITEMS: ModeIndicatorMenuItem[] = [
  { targetId: 'shell', word: 'Run' },
  { targetId: 'assistant', word: 'Ask' },
]

function ModeIndicatorPreview(props: {
  word: string
  ariaLabel: string
  tone: 'neutral' | 'info'
  variant: 'default' | 'field'
  targetId: string
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const button = createModeIndicator({
      word: props.word,
      ariaLabel: props.ariaLabel,
      tone: props.tone,
      targetId: props.targetId,
      variant: props.variant === 'field' ? 'field' : undefined,
      items: ITEMS,
      onSelect: () => undefined,
    })
    host.replaceChildren(button)
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}

const meta = {
  title: 'UI/ModeIndicator',
  component: ModeIndicatorPreview,
  parameters: {
    docs: {
      description: {
        component: 'Vanilla-emitted target switch button with an attached context menu.',
      },
    },
  },
  argTypes: {
    word: { control: 'text' },
    ariaLabel: { control: 'text' },
    tone: { control: 'select', options: ['neutral', 'info'] },
    variant: { control: 'select', options: ['default', 'field'] },
  },
  args: {
    word: 'Run',
    ariaLabel: 'Enter goes to Run. Click to choose.',
    tone: 'neutral',
    variant: 'default',
    targetId: 'shell',
  },
} satisfies Meta<typeof ModeIndicatorPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const FieldAsk: Story = {
  args: {
    word: 'Ask',
    ariaLabel: 'Enter goes to Ask. Click to choose.',
    tone: 'info',
    variant: 'field',
    targetId: 'assistant',
  },
}
