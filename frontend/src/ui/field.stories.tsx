import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Field } from './field'

const meta = {
  title: 'UI/Field',
  component: Field,
  parameters: {
    docs: {
      description: {
        component: 'Label, description and error wrapper for a form control row.',
      },
    },
  },
  argTypes: {
    label: { control: 'text' },
    description: { control: 'text' },
    error: { control: 'text' },
    required: { control: 'boolean' },
    orientation: { control: 'select', options: ['vertical', 'horizontal'] },
    labelProminence: { control: 'select', options: ['secondary', 'primary'] },
  },
  args: {
    for: 'story-field',
    label: 'Hostname',
    description: 'The address used to open the remote shell.',
    error: '',
    required: false,
    orientation: 'vertical',
    children: undefined,
  },
  render: (args) => (
    <Field
      for="story-field"
      label={typeof args.label === 'string' ? args.label : 'Hostname'}
      description={typeof args.description === 'string' ? args.description : undefined}
      error={typeof args.error === 'string' && args.error.length > 0 ? args.error : undefined}
      required={args.required === true}
      orientation={args.orientation === 'horizontal' ? 'horizontal' : 'vertical'}
      labelProminence={args.labelProminence === 'primary' ? 'primary' : 'secondary'}
    >
      <input class="ui-text-field__input" type="text" value="staging.example.com" readonly />
    </Field>
  ),
} satisfies Meta<typeof Field>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Horizontal: Story = {
  args: { orientation: 'horizontal', labelProminence: 'primary' },
}

export const WithError: Story = {
  args: { error: 'Enter a hostname to continue.' },
}
