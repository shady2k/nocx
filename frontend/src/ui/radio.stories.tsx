import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Radio } from './radio'

const meta = {
  title: 'UI/Radio',
  component: Radio,
  parameters: {
    docs: {
      description: {
        component: 'Native radio control with label, name, value and controlled checked state.',
      },
    },
  },
  argTypes: {
    value: { control: 'text' },
    label: { control: 'text' },
    checked: { control: 'boolean' },
    disabled: { control: 'boolean' },
  },
  args: {
    value: 'key',
    name: 'auth-method',
    label: 'Private key',
    checked: true,
    disabled: false,
    onChange: () => undefined,
  },
} satisfies Meta<typeof Radio>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Unchecked: Story = {
  args: { checked: false, value: 'password', label: 'Password' },
}
