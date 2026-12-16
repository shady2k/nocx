import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Tabs, type TabItem } from './tabs'

const ITEMS: TabItem[] = [
  { id: 'general', label: 'General', content: () => <p>General settings</p> },
  { id: 'terminal', label: 'Terminal', content: () => <p>Terminal settings</p> },
  {
    id: 'advanced',
    label: 'Advanced',
    status: { tone: 'warning', accessibleName: 'Needs attention' },
    content: () => <p>Advanced settings</p>,
  },
]

const meta = {
  title: 'UI/Tabs',
  component: Tabs,
  parameters: {
    docs: {
      description: {
        component:
          'Vertical or horizontal tab navigation with roving keyboard focus and status dots.',
      },
    },
  },
  argTypes: {
    active: { control: 'select', options: ['general', 'terminal', 'advanced'] },
    orientation: { control: 'select', options: ['vertical', 'horizontal'] },
    ariaLabel: { control: 'text' },
  },
  args: {
    items: ITEMS,
    active: 'general',
    orientation: 'vertical',
    ariaLabel: 'Settings sections',
    onChange: () => undefined,
  },
} satisfies Meta<typeof Tabs>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Horizontal: Story = {
  args: { orientation: 'horizontal', active: 'terminal' },
}
