import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { ActivityRail, type ActivityRailGroup } from './activity-rail'

const noop = (): void => undefined

const TOP: ActivityRailGroup[] = [
  {
    id: 'views',
    label: 'Views',
    buttons: [
      {
        id: 'terminal',
        title: 'Terminal',
        icon: 'MonitorIcon',
        selected: true,
        railIndicator: true,
        data: { 'data-view': 'terminal' },
        onClick: noop,
      },
      {
        id: 'connections',
        title: 'Connections',
        icon: 'PlugIcon',
        data: { 'data-view': 'connections' },
        onClick: noop,
      },
      {
        id: 'files',
        title: 'Files',
        icon: 'FolderIcon',
        badge: { text: '3' },
        data: { 'data-view': 'files' },
        onClick: noop,
      },
      {
        id: 'git',
        title: 'Git',
        icon: 'GitBranchIcon',
        progress: 0.6,
        progressLabel: 'Operation progress',
        data: { 'data-view': 'git' },
        onClick: noop,
      },
    ],
  },
]

const BOTTOM: ActivityRailGroup[] = [
  {
    id: 'actions',
    label: 'Actions',
    buttons: [
      {
        id: 'settings',
        title: 'Settings',
        icon: 'SettingsIcon',
        data: { 'data-action': 'settings' },
        onClick: noop,
      },
      {
        id: 'updates',
        title: 'Updates',
        icon: 'RocketIcon',
        dot: { tone: 'warning', accessibleName: 'Update available', icon: 'ArrowDownIcon' },
        data: { 'data-action': 'updates' },
        onClick: noop,
      },
    ],
  },
]

const meta = {
  title: 'UI/ActivityRail',
  component: ActivityRail,
  parameters: {
    docs: {
      description: {
        component: 'Right-hand activity rail with keyboard roving and icon-button slots.',
      },
    },
  },
  argTypes: {
    label: { control: 'text' },
  },
  args: {
    label: 'Workspace',
    top: TOP,
    bottom: BOTTOM,
  },
  render: (args) => (
    <div class="nocx-story-rail">
      <ActivityRail
        label={typeof args.label === 'string' ? args.label : 'Workspace'}
        top={TOP}
        bottom={BOTTOM}
      />
    </div>
  ),
} satisfies Meta<typeof ActivityRail>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
