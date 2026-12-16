import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { createSecretPickerField } from './secret-picker-field'

function PickerFieldPreview(props: { initialText: string; label: string; open: boolean }) {
  let input!: HTMLInputElement
  let controller: ReturnType<typeof createSecretPickerField> | undefined
  createEffect(() => {
    input.value = props.initialText
    const picker = createSecretPickerField({
      source: {
        status: () => Promise.resolve({ state: 'unsealed' }),
        list: () => Promise.resolve([{ id: 'secrow:storybook-registry', name: 'Registry token' }]),
        requestUnseal: () => Promise.resolve(),
        requestSetup: () => Promise.resolve(true),
        requestCreate: (name) => Promise.resolve({ id: 'secrow:storybook-created', name }),
      },
      labels: { listbox: 'Demo vault secrets' },
      anchor: () => input,
      value: () => input.value,
      onChange: (value, caret) => {
        input.value = value
        input.focus()
        input.setSelectionRange(caret, caret)
      },
    })
    controller = picker
    if (props.open) {
      input.setSelectionRange(input.value.length, input.value.length)
      picker.onInput(input.value, input.value.length)
    }
    onCleanup(() => picker.destroy())
  })
  return (
    <div class="nocx-story-row">
      <input
        ref={input}
        aria-label={props.label}
        placeholder="Type @ to find a secret"
        onInput={() => controller?.onInput(input.value, input.selectionStart ?? input.value.length)}
        onKeyDown={(event) => {
          controller?.onKeyDown(event)
        }}
      />
      <Button
        onClick={() =>
          controller?.openForStore({
            start: input.selectionStart ?? 0,
            end: input.selectionEnd ?? 0,
          })
        }
      >
        Open vault
      </Button>
    </div>
  )
}

const meta = {
  title: 'UI/SecretPickerField',
  component: PickerFieldPreview,
  argTypes: {
    initialText: { control: 'text' },
    label: { control: 'text' },
    open: { control: 'boolean' },
  },
  args: { initialText: '@reg', label: 'Registry credential', open: true },
} satisfies Meta<typeof PickerFieldPreview>

export default meta
type Story = StoryObj<typeof meta>

export const ReferenceSuggestions: Story = {}
export const StoreFromField: Story = { args: { initialText: 'demo-value', open: false } }
