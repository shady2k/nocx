import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
// The story demonstrates the production composition, not a UI-kit dependency.
// eslint-disable-next-line no-restricted-imports
import { CommandSnapshotStore } from '../command-snapshot'
// eslint-disable-next-line no-restricted-imports
import { createAnswerBody } from '../scrollback/answer-body'

function MarkdownPreview(props: { text: string }) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    host.replaceChildren()
    const body = createAnswerBody(host, { store: new CommandSnapshotStore() })
    body.append(props.text)
    body.finish()
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}
const meta = {
  title: 'UI/AnswerMarkdown',
  component: MarkdownPreview,
  args: {
    text: '# Heading\n- List item\n> Quote\nInline `code` and **emphasis**\n| Name | Value |\n| --- | ---: |\n| one | 1 |',
  },
  argTypes: { text: { control: 'text' } },
} satisfies Meta<typeof MarkdownPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const Empty: Story = { args: { text: '' } }
