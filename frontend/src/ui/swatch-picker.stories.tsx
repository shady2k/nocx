import { createEffect, createSignal } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { SwatchPicker } from './swatch-picker'

function SwatchPreview(props: {
  value: 'blue' | 'green' | 'red' | 'none'
  allowNone: boolean
  ariaLabel: string
}) {
  const [value, setValue] = createSignal<string | null>(null)
  createEffect(() => setValue(props.value === 'none' ? null : props.value))
  return (
    <SwatchPicker
      options={[
        { value: 'blue', label: 'Blue', token: '--ws-blue' },
        { value: 'green', label: 'Green', token: '--ws-green' },
        { value: 'red', label: 'Red', token: '--ws-red' },
      ]}
      ariaLabel={props.ariaLabel}
      allowNone={props.allowNone}
      value={value()}
      onChange={setValue}
    />
  )
}

const meta = {
  title: 'UI/SwatchPicker',
  component: SwatchPreview,
  argTypes: {
    value: { control: 'select', options: ['blue', 'green', 'red', 'none'] },
    allowNone: { control: 'boolean' },
    ariaLabel: { control: 'text' },
  },
  args: { value: 'blue', allowNone: true, ariaLabel: 'Tab colour' },
} satisfies Meta<typeof SwatchPreview>

export default meta
type Story = StoryObj<typeof meta>

export const SelectedColour: Story = {}
export const NoColour: Story = { args: { value: 'none' } }
export const ColoursOnly: Story = { args: { allowNone: false } }
