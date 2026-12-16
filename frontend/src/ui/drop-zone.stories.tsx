import { createEffect, createSignal, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { DropZone } from './drop-zone'

function DropZonePreview(props: { hint: string; accept: string; dragging: boolean }) {
  let host!: HTMLDivElement
  const [files, setFiles] = createSignal<File[]>([])
  createEffect(() => {
    // Enter the component's drag state through the same DOM event as a file drag.
    const type = props.dragging ? 'dragover' : 'dragleave'
    host.firstElementChild?.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true }))
  })
  return (
    <div ref={host}>
      <DropZone
        target="story-import"
        sessionId={null}
        hint={props.hint}
        accept={props.accept}
        pickLabel="Choose file"
        onFiles={setFiles}
      >
        <Show when={files().length > 0}>
          <p role="status">
            {files()
              .map((file) => file.name)
              .join(', ')}
          </p>
        </Show>
      </DropZone>
    </div>
  )
}

const meta = {
  title: 'UI/DropZone',
  component: DropZonePreview,
  argTypes: {
    hint: { control: 'text' },
    accept: { control: 'text' },
    dragging: { control: 'boolean' },
  },
  args: { hint: 'Drop connection settings here', accept: '.json', dragging: false },
} satisfies Meta<typeof DropZonePreview>

export default meta
type Story = StoryObj<typeof meta>

export const AtRest: Story = {}
export const Dragging: Story = { args: { dragging: true } }
