import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { WatchBadge } from './watch-badge'

const meta = {
  title: 'UI/WatchBadge',
  component: WatchBadge,
  parameters: {
    docs: {
      description: {
        component:
          'Files watch state slot that shows a warning badge only for a degraded local watch.',
      },
    },
  },
  argTypes: {
    mode: { control: 'select', options: ['watching', 'polling'] },
    reason: { control: 'text' },
    local: { control: 'boolean' },
    pollingLabel: { control: 'text' },
  },
  args: {
    testId: 'files-watch',
    mode: 'polling',
    reason: 'Native file watching is unavailable on this machine.',
    local: true,
    pollingLabel: 'Polling',
  },
  render: (args) => (
    <div class="nocx-story-terminal">
      <WatchBadge
        testId="files-watch"
        mode={args.mode === 'watching' ? 'watching' : 'polling'}
        reason={typeof args.reason === 'string' ? args.reason : null}
        local={args.local !== false}
        pollingLabel={typeof args.pollingLabel === 'string' ? args.pollingLabel : 'Polling'}
      />
    </div>
  ),
} satisfies Meta<typeof WatchBadge>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Watching: Story = {
  args: { mode: 'watching' },
}

export const RemoteBinding: Story = {
  args: { local: false },
}
