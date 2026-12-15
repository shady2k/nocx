import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { EmptyState } from './empty-state'
import { Button } from './button'
import { PlugIcon } from './icons'

const meta = {
  title: 'UI/EmptyState',
  component: EmptyState,
  parameters: {
    docs: {
      description: {
        component: 'Centered empty-state message with optional icon, description and action.',
      },
    },
  },
  argTypes: {
    title: { control: 'text' },
    description: { control: 'text' },
    actionsLayout: { control: 'select', options: ['row', 'stacked'] },
  },
  args: {
    title: 'No connections yet',
    description: 'Create a connection to reach a remote host.',
    actionsLayout: 'row',
    icon: undefined,
    action: undefined,
  },
  render: (args) => (
    <EmptyState
      title={typeof args.title === 'string' ? args.title : 'No connections yet'}
      description={typeof args.description === 'string' ? args.description : undefined}
      actionsLayout={args.actionsLayout === 'stacked' ? 'stacked' : 'row'}
      icon={<PlugIcon />}
      action={
        <Button variant="primary" onClick={() => undefined}>
          New connection
        </Button>
      }
    />
  ),
} satisfies Meta<typeof EmptyState>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Stacked: Story = {
  args: { actionsLayout: 'stacked' },
}
