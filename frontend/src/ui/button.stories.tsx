import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'

const meta = {
  title: 'UI/Button',
  component: Button,
  parameters: {
    docs: {
      description: {
        component: 'Primary action control with variants, sizes, tones and selection state.',
      },
    },
  },
  argTypes: {
    children: { control: 'text', description: 'Visible button label' },
    variant: {
      control: 'select',
      options: ['default', 'primary', 'danger', 'ghost', 'dashed', 'workspace', 'chip'],
    },
    size: { control: 'select', options: ['sm', 'md'] },
    disabled: { control: 'boolean' },
    selected: { control: 'boolean' },
    title: { control: 'text' },
    suffix: { control: 'text' },
  },
  args: {
    children: 'Save changes',
    variant: 'primary',
    size: 'md',
    disabled: false,
    selected: false,
    title: 'Save changes',
    suffix: '',
    onClick: () => undefined,
  },
} satisfies Meta<typeof Button>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Secondary: Story = {
  args: { children: 'Cancel', variant: 'default', title: 'Cancel', suffix: '' },
}

export const Danger: Story = {
  args: {
    children: 'Delete connection',
    variant: 'danger',
    title: 'Delete connection',
    suffix: '',
  },
}

export const Small: Story = {
  args: { children: 'Retry', variant: 'default', size: 'sm', title: 'Retry', suffix: '' },
}
