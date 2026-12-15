import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { createComposerFrame } from './composer-frame'
import { createPromptContext } from './prompt-context'

function ComposerFramePreview(props: {
  path: string
  branch: string
  surface: 'inline' | 'summon'
  focused: boolean
  submitHint: string
  newlineHint: string
  draft: string
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const chrome = document.createElement('div')
    chrome.className = 'nocx-editor-chrome'
    chrome.append(
      createPromptContext({
        path: props.path,
        branch: props.branch.length > 0 ? props.branch : undefined,
      }),
    )
    const frame = createComposerFrame(chrome, {
      submit: props.submitHint,
      newline: props.newlineHint,
    })
    frame.setSurface(props.surface)
    frame.setFocused(props.focused)
    const draft = document.createElement('span')
    draft.className = 'ui-composer-frame__draft'
    draft.textContent = props.draft
    frame.editor.append(draft)
    host.replaceChildren(frame.root)
    onCleanup(() => frame.dispose())
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}

const meta = {
  title: 'UI/ComposerFrame',
  component: ComposerFramePreview,
  parameters: {
    docs: {
      description: {
        component:
          'Vanilla-emitted composer card shell with prompt chrome, editor slot, submit slot and hints.',
      },
    },
  },
  argTypes: {
    path: { control: 'text' },
    branch: { control: 'text' },
    surface: { control: 'select', options: ['inline', 'summon'] },
    focused: { control: 'boolean' },
    submitHint: { control: 'text' },
    newlineHint: { control: 'text' },
    draft: { control: 'text' },
  },
  args: {
    path: '~/repos/nocx',
    branch: 'main',
    surface: 'inline',
    focused: true,
    submitHint: 'Send',
    newlineHint: 'New line',
    draft: 'Ask nocx to inspect the build',
  },
} satisfies Meta<typeof ComposerFramePreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const UnfocusedSummon: Story = {
  args: { surface: 'summon', focused: false, draft: '' },
}
