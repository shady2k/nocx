import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { ConnectionIndicator } from './connection-indicator'

const meta = {
  title: 'UI/ConnectionIndicator',
  component: ConnectionIndicator,
  parameters: {
    docs: {
      description: {
        component: 'Corner status indicator for slow or unreachable connections.',
      },
    },
  },
  argTypes: {
    condition: { control: 'select', options: ['slow', 'unreachable'] },
    observedAgo: { control: 'text' },
  },
  args: {
    condition: 'slow',
    roundTripMs: 820,
    observedAgo: 'Last checked 12 s ago',
  },
  render: (args) => (
    <div class="nocx-story-terminal">
      <ConnectionIndicator
        condition={args.condition === 'unreachable' ? 'unreachable' : 'slow'}
        roundTripMs={args.roundTripMs}
        observedAgo={typeof args.observedAgo === 'string' ? args.observedAgo : undefined}
      />
    </div>
  ),
} satisfies Meta<typeof ConnectionIndicator>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Unreachable: Story = {
  args: { condition: 'unreachable', roundTripMs: null },
}
