import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Caption } from './caption'

const meta = {
  title: 'UI/Caption',
  component: Caption,
  parameters: {
    docs: {
      description: {
        component: 'Group caption typography; default size or inherited context size.',
      },
    },
  },
  argTypes: {
    children: { control: 'text' },
  },
  args: {
    children: 'Connections',
  },
} satisfies Meta<typeof Caption>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Context: Story = {
  args: { size: 'context', children: 'Workspace' },
}
