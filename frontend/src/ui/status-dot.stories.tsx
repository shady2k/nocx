import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { StatusDot } from './status-dot'

const meta = {
  title: 'UI/StatusDot',
  component: StatusDot,
  parameters: {
    docs: {
      description: {
        component: 'Status dot paired with a visible label and an accessible state name.',
      },
    },
  },
  argTypes: {
    tone: { control: 'select', options: ['ok', 'warning', 'error', 'neutral'] },
    accessibleName: { control: 'text' },
    children: { control: 'text' },
  },
  args: {
    tone: 'ok',
    accessibleName: 'Connected',
    children: 'Connection',
  },
} satisfies Meta<typeof StatusDot>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Warning: Story = {
  args: { tone: 'warning', accessibleName: 'Answering slowly', children: 'Connection' },
}
