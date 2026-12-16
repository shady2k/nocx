import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { PersonMessage } from './person-message'

function PersonMessagePreview(props: {
  text: string
  state: 'steered' | 'next_question'
  label: string
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    host.replaceChildren(
      new PersonMessage(
        props.text,
        { label: props.label, aria: 'Your message', queued: 'Queued for the next question' },
        props.state,
      ).root,
    )
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}
const meta = {
  title: 'UI/PersonMessage',
  component: PersonMessagePreview,
  args: { text: 'Please explain the result.', state: 'steered', label: 'You' },
  argTypes: {
    text: { control: 'text' },
    state: { control: 'select', options: ['steered', 'next_question'] },
    label: { control: 'text' },
  },
} satisfies Meta<typeof PersonMessagePreview>
export default meta
type Story = StoryObj<typeof meta>
export const Sent: Story = {}
export const Queued: Story = { args: { state: 'next_question' } }
