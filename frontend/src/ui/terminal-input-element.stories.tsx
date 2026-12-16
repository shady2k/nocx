import { createEffect, createSignal, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { createTerminalInput } from './terminal-input-element'

function TerminalInputPreview(props: { value: string; placeholder: string; disabled: boolean }) {
  let host: HTMLDivElement | undefined
  let input: HTMLTextAreaElement | undefined
  const [typed, setTyped] = createSignal('')
  createEffect(() => {
    if (!host) return
    input = createTerminalInput()
    input.value = props.value
    input.placeholder = props.placeholder
    input.disabled = props.disabled
    input.addEventListener('input', () => setTyped(input?.value ?? ''))
    setTyped(input.value)
    host.replaceChildren(input)
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <Button onClick={() => input?.focus()} disabled={props.disabled}>
        Focus terminal input
      </Button>
      <div ref={host} />
      <output aria-live="polite">{typed()}</output>
    </div>
  )
}
const meta = {
  title: 'UI/TerminalInput',
  component: TerminalInputPreview,
  args: { value: '', placeholder: 'Type a command', disabled: false },
  argTypes: {
    value: { control: 'text' },
    placeholder: { control: 'text' },
    disabled: { control: 'boolean' },
  },
} satisfies Meta<typeof TerminalInputPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const Filled: Story = { args: { value: 'git status' } }
export const Disabled: Story = { args: { disabled: true } }
