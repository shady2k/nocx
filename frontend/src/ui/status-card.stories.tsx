import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { StatusCard } from './status-card'
import { Button } from './button'
import { AlertCircleIcon } from './icons'

const meta = {
  title: 'UI/StatusCard',
  component: StatusCard,
  parameters: {
    docs: {
      description: {
        component: 'Tone-bearing status panel with title, description, icon and one action slot.',
      },
    },
  },
  argTypes: {
    title: { control: 'text' },
    description: { control: 'text' },
    tone: { control: 'select', options: ['neutral', 'ok', 'warning', 'danger'] },
    density: { control: 'select', options: ['default', 'compact'] },
    actionsLayout: { control: 'select', options: ['inline', 'stacked'] },
    band: { control: 'boolean' },
    prose: { control: 'boolean' },
  },
  args: {
    title: 'Connection closed',
    description: 'The remote host ended the session. Reconnect to continue working.',
    tone: 'danger',
    density: 'default',
    actionsLayout: 'inline',
    band: false,
    prose: false,
    icon: undefined,
    action: undefined,
  },
  render: (args) => (
    <StatusCard
      title={typeof args.title === 'string' ? args.title : 'Connection closed'}
      description={typeof args.description === 'string' ? args.description : undefined}
      tone={
        args.tone === 'ok' || args.tone === 'warning' || args.tone === 'neutral'
          ? args.tone
          : 'danger'
      }
      density={args.density === 'compact' ? 'compact' : 'default'}
      actionsLayout={args.actionsLayout === 'stacked' ? 'stacked' : 'inline'}
      band={args.band === true}
      prose={args.prose === true}
      icon={<AlertCircleIcon />}
      action={
        <Button variant="primary" onClick={() => undefined}>
          Reconnect
        </Button>
      }
    />
  ),
} satisfies Meta<typeof StatusCard>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Compact: Story = {
  args: { density: 'compact', tone: 'warning', title: 'Watch mode degraded' },
}

export const Success: Story = {
  args: {
    tone: 'ok',
    title: 'Connection saved',
    description: 'The new connection is ready to use.',
  },
}
