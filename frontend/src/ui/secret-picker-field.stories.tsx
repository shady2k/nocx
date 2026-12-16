import { createEffect, createSignal, on, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { LockIcon } from './icons'
import { createSecretPickerField } from './secret-picker-field'
import { TextField } from './text-field'

function PickerFieldPreview(props: {
  initialText: string
  label: string
  open: boolean
  mode: 'reference' | 'store'
}) {
  let host!: HTMLDivElement
  let controller: ReturnType<typeof createSecretPickerField> | undefined
  const [text, setText] = createSignal('')
  const field = () => host.querySelector('input')

  createEffect(
    on(
      () => [props.initialText, props.open, props.mode] as const,
      ([initialText, open, mode]) => {
        const input = field()
        if (!input) return
        setText(initialText)
        const picker = createSecretPickerField({
          source: {
            status: () => Promise.resolve({ state: 'unsealed' }),
            list: () =>
              Promise.resolve([{ id: 'secrow:storybook-registry', name: 'Registry token' }]),
            requestUnseal: () => Promise.resolve(),
            requestSetup: () => Promise.resolve(true),
            requestCreate: (name) => Promise.resolve({ id: 'secrow:storybook-created', name }),
          },
          labels: { listbox: 'Demo vault secrets' },
          anchor: () => input,
          value: text,
          onChange: (value, caret) => {
            setText(value)
            queueMicrotask(() => {
              if (!input.isConnected) return
              input.focus()
              input.setSelectionRange(caret, caret)
            })
          },
        })
        controller = picker
        if (open) {
          const caret = initialText.length
          if (mode === 'store') picker.openForStore({ start: caret, end: caret })
          else picker.onInput(initialText, caret)
        }
        onCleanup(() => picker.destroy())
      },
    ),
  )

  return (
    <div ref={host} class="nocx-story-column">
      <TextField
        id="story-secret-reference"
        ariaLabel={props.label}
        placeholder="Type @ to find a secret"
        value={text()}
        onInput={(value) => {
          setText(value)
          controller?.onInput(value, field()?.selectionStart ?? value.length)
        }}
        onKeyDown={(event) => {
          controller?.onKeyDown(event)
        }}
        trailingAction={{
          ariaLabel: 'Store in vault',
          onClick: (selection) => controller?.openForStore(selection),
          children: <LockIcon />,
        }}
      />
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
    mode: { control: 'select', options: ['reference', 'store'] },
  },
  args: { initialText: '@reg', label: 'Registry credential', open: true, mode: 'reference' },
} satisfies Meta<typeof PickerFieldPreview>

export default meta
type Story = StoryObj<typeof meta>

export const ReferenceSuggestions: Story = {}
export const StoreFromField: Story = { args: { initialText: 'demo-value', mode: 'store' } }
