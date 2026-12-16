import { createSignal } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { GroupedRail } from './grouped-rail'

const meta = {
  title: 'UI/GroupedRail',
  component: GroupedRail,
  parameters: {
    docs: {
      description: {
        component: 'Settings navigation with top-level items, ordered groups and optional counts.',
      },
    },
  },
  argTypes: {
    label: { control: 'text' },
  },
  args: {
    label: 'Settings sections',
    groups: [
      { id: 'assistant', title: 'Assistant', order: 20 },
      { id: 'workspace', title: 'Workspace', order: 10 },
    ],
    items: [],
  },
  render: (args) => {
    const [active, setActive] = createSignal('permissions')
    const entries = [
      { id: 'connections', title: 'Connections' },
      { id: 'appearance', title: 'Appearance', groupId: 'workspace' },
      { id: 'permissions', title: 'Permissions', groupId: 'assistant', count: () => 2 },
    ]
    return (
      <div style={{ width: '200px' }}>
        <GroupedRail
          label={args.label}
          groups={args.groups}
          items={entries.map((entry) => ({
            ...entry,
            active: () => active() === entry.id,
            onSelect: () => setActive(entry.id),
          }))}
        />
      </div>
    )
  },
} satisfies Meta<typeof GroupedRail>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
