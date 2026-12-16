import { createEffect, createSignal } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { SuggestionField, type SuggestionFieldProps } from './suggestion-field'

type PreviewProps = Pick<
  SuggestionFieldProps,
  'label' | 'value' | 'variant' | 'suggestions' | 'error' | 'disabled' | 'placeholder'
>

function SuggestionPreview(props: PreviewProps) {
  const [value, setValue] = createSignal('')
  createEffect(() => setValue(props.value))
  return <SuggestionField {...props} id="story-suggestion" value={value()} onInput={setValue} />
}

const meta = {
  title: 'UI/SuggestionField',
  component: SuggestionPreview,
  argTypes: {
    variant: { control: 'select', options: ['free', 'bound'] },
    label: { control: 'text' },
    value: { control: 'text' },
    suggestions: { control: 'object' },
    error: { control: 'text' },
    disabled: { control: 'boolean' },
    placeholder: { control: 'text' },
  },
  args: {
    label: 'Shell',
    value: '',
    variant: 'free',
    placeholder: 'Choose or type a shell',
    suggestions: ['bash', 'fish', 'zsh'],
  },
} satisfies Meta<typeof SuggestionPreview>

export default meta
type Story = StoryObj<typeof meta>

export const FreeInput: Story = {}
export const BoundOptions: Story = {
  args: {
    label: 'Connection',
    variant: 'bound',
    value: 'local',
    placeholder: 'Choose a connection',
    suggestions: [
      { value: 'local', label: 'Local shell' },
      { value: 'stage', label: 'Staging SSH' },
    ],
  },
}
export const ErrorState: Story = { args: { error: 'Select a shell to continue.' } }
export const NoSuggestions: Story = { args: { suggestions: [] } }
