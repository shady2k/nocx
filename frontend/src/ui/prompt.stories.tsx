import { createSignal, For } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { Prompt } from './prompt'
import { Stack } from './stack'
import { TextField } from './text-field'

function PromptPreview(props: {
  title: string
  placement: 'floating' | 'top-sheet'
  actionsLayout: 'row' | 'stacked'
  density: 'default' | 'compact'
  modal: boolean
  overflow: boolean
}) {
  const [open, setOpen] = createSignal(true)
  const [note, setNote] = createSignal('')
  const close = () => setOpen(false)
  return (
    <>
      <Button onClick={() => setOpen(true)}>Open prompt</Button>
      <Prompt
        open={open()}
        placement={props.placement}
        actionsLayout={props.actionsLayout}
        density={props.density}
        modal={props.modal}
        title={props.title}
        ariaLabel={props.title}
        onClose={close}
        onSubmit={close}
        actions={
          <>
            <Button onClick={close}>Cancel</Button>
            <Button variant="primary" onClick={close}>
              Continue
            </Button>
          </>
        }
      >
        <Stack>
          <p>Confirm the files to copy to the archive.</p>
          <For each={props.overflow ? Array.from({ length: 45 }, (_, index) => index + 1) : []}>
            {(index) => <p>reports/summary-{index}.txt</p>}
          </For>
          <TextField id="archive-note" label="Note" value={note()} onInput={setNote} />
        </Stack>
      </Prompt>
    </>
  )
}

const meta = {
  title: 'UI/Prompt',
  component: PromptPreview,
  argTypes: {
    title: { control: 'text' },
    placement: { control: 'select', options: ['floating', 'top-sheet'] },
    actionsLayout: { control: 'select', options: ['row', 'stacked'] },
    density: { control: 'select', options: ['default', 'compact'] },
    modal: { control: 'boolean' },
    overflow: { control: 'boolean' },
  },
  args: {
    title: 'Archive files',
    placement: 'floating',
    actionsLayout: 'row',
    density: 'default',
    modal: true,
    overflow: false,
  },
} satisfies Meta<typeof PromptPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Floating: Story = {}
export const NonModalTopSheet: Story = {
  args: { placement: 'top-sheet', actionsLayout: 'stacked', density: 'compact', modal: false },
}
export const Overflow: Story = { args: { overflow: true } }
