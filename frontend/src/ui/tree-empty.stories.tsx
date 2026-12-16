import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { TreeEmpty } from './tree-empty'

const meta = {
  title: 'UI/TreeEmpty',
  component: TreeEmpty,
  argTypes: {
    depth: { control: { type: 'number', min: 0, max: 6 } },
    label: { control: 'text' },
  },
  args: { depth: 1 },
} satisfies Meta<typeof TreeEmpty>

export default meta
type Story = StoryObj<typeof meta>

export const EmptyFolder: Story = {}
export const NoMatches: Story = { args: { depth: 3, label: 'No matching files' } }
