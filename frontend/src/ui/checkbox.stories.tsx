import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Checkbox } from './checkbox'

const meta = {
  title: 'UI/Checkbox',
  component: Checkbox,
  parameters: {
    docs: {
      description: {
        component: 'Checkbox and switch form controls with controlled checked state.',
      },
    },
  },
  argTypes: {
    checked: { control: 'boolean' },
    label: { control: 'text' },
    variant: { control: 'select', options: ['checkbox', 'switch'] },
    disabled: { control: 'boolean' },
  },
  args: {
    checked: true,
    label: 'Remember this host',
    variant: 'checkbox',
    disabled: false,
    onChange: () => undefined,
  },
} satisfies Meta<typeof Checkbox>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Unchecked: Story = {
  args: { checked: false },
}

export const Switch: Story = {
  args: { variant: 'switch', label: 'Keep terminal open', checked: true },
}
