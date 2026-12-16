import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Badge, type BadgeProps } from './badge'
import { createBadge } from './badge-element'

const meta = {
  title: 'UI/Badge',
  component: Badge,
  parameters: {
    docs: {
      description: {
        component: 'Compact status or category chip with tones and an opaque solid variant.',
      },
    },
  },
  argTypes: {
    children: { control: 'text' },
    tone: { control: 'select', options: ['neutral', 'info', 'success', 'warning', 'danger'] },
    variant: { control: 'select', options: [undefined, 'solid'] },
    truncate: { control: 'boolean' },
    title: { control: 'text' },
  },
  args: {
    children: 'Beta',
    tone: 'neutral',
    truncate: false,
    title: 'Feature state',
  },
} satisfies Meta<typeof Badge>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Success: Story = {
  args: { children: 'Connected', tone: 'success', title: 'Connection state' },
}

export const SolidDanger: Story = {
  args: { children: '3', tone: 'danger', variant: 'solid', title: 'Three errors' },
}

function ImperativeBadge(props: BadgeProps) {
  let host!: HTMLSpanElement
  createEffect(() => {
    const badge = createBadge({
      text: String(props.children ?? ''),
      tone: props.tone,
      variant: props.variant,
      truncate: props.truncate,
      title: props.title,
    })
    host.replaceChildren(badge)
    onCleanup(() => badge.remove())
  })
  return <span ref={host} />
}

export const Imperative: Story = {
  args: { children: 'Connected', tone: 'success' },
  render: (args) => <ImperativeBadge {...args} />,
}
