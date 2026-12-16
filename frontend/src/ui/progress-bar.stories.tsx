import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { ProgressBar } from './progress-bar'

const meta = {
  title: 'UI/ProgressBar',
  component: ProgressBar,
  parameters: {
    docs: {
      description: {
        component: 'Determinate progress bar, clamp-safe, with an accessible label.',
      },
    },
  },
  argTypes: {
    ariaLabel: { control: 'text' },
    size: { control: 'select', options: ['sm', 'md'] },
  },
  args: {
    value: 0.62,
    ariaLabel: 'Export progress',
    size: 'md',
  },
} satisfies Meta<typeof ProgressBar>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Small: Story = {
  args: { size: 'sm', value: 0.35 },
}
