import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { TextField } from './text-field'

const meta = {
  title: 'UI/TextField',
  component: TextField,
  parameters: {
    docs: {
      description: {
        component: 'Single-line or multiline text field with label, description, error and marks.',
      },
    },
  },
  argTypes: {
    value: { control: 'text' },
    label: { control: 'text' },
    placeholder: { control: 'text' },
    description: { control: 'text' },
    multiline: { control: 'boolean' },
    wrap: { control: 'boolean' },
    disabled: { control: 'boolean' },
    required: { control: 'boolean' },
    type: { control: 'select', options: ['text', 'number', 'password'] },
  },
  args: {
    id: 'field-host',
    label: 'Hostname',
    description: 'The address used to open the remote shell.',
    value: 'staging.example.com',
    placeholder: 'host.example.com',
    type: 'text',
    multiline: false,
    wrap: false,
    disabled: false,
    required: false,
    onInput: () => undefined,
  },
} satisfies Meta<typeof TextField>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Multiline: Story = {
  args: {
    label: 'Notes',
    description: 'Working notes kept beside the connection.',
    value: 'Use the staging jump host.',
    multiline: true,
    wrap: true,
  },
}

export const ErrorState: Story = {
  args: {
    value: '',
    error: 'Enter a hostname to continue.',
  },
}
