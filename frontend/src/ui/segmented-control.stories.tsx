import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { SegmentedControl } from './segmented-control'

const meta = {
  title: 'UI/SegmentedControl',
  component: SegmentedControl,
  parameters: {
    docs: {
      description: {
        component: 'Single-choice segmented control with roving focus and arrow-key selection.',
      },
    },
  },
  argTypes: {
    value: { control: 'select', options: ['local', 'ssh'] },
    ariaLabel: { control: 'text' },
    disabled: { control: 'boolean' },
  },
  args: {
    value: 'local',
    ariaLabel: 'Connection scope',
    disabled: false,
    options: [
      { value: 'local', label: 'Local' },
      { value: 'ssh', label: 'SSH' },
    ],
    onChange: () => undefined,
  },
} satisfies Meta<typeof SegmentedControl>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Disabled: Story = {
  args: { disabled: true },
}
