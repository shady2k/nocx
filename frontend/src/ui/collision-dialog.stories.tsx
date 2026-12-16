import { createSignal, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { CollisionDialog, type CollisionResult } from './collision-dialog'

const labels = {
  title: 'File already exists',
  overwrite: 'Overwrite',
  keepBoth: 'Keep both',
  skip: 'Skip',
  existsIn: 'already exists in',
  applyOne: 'Apply to the next file too',
  applyMany: (count: number) => `Apply to the other ${count} files`,
  closeAria: 'Close',
  closeTitle: 'Close',
}

function CollisionPreview(props: { name: string; destination: string; remaining: number }) {
  const [result, setResult] = createSignal<CollisionResult>()
  return (
    <Show
      when={result()}
      keyed
      fallback={<CollisionDialog request={props} labels={labels} onResolve={setResult} />}
    >
      {(answer) => (
        <>
          <p role="status">
            {answer.answer} · {answer.applyToAll ? 'all remaining files' : 'this file only'}
          </p>
          <Button onClick={() => setResult(undefined)}>Ask again</Button>
        </>
      )}
    </Show>
  )
}

const meta = {
  title: 'UI/CollisionDialog',
  component: CollisionPreview,
  argTypes: {
    name: { control: 'text' },
    destination: { control: 'text' },
    remaining: { control: { type: 'number', min: 1, max: 20, step: 1 } },
  },
  args: { name: 'report.txt', destination: '/srv/archive', remaining: 1 },
} satisfies Meta<typeof CollisionPreview>

export default meta
type Story = StoryObj<typeof meta>

export const SingleFile: Story = {}
export const Batch: Story = { args: { remaining: 4 } }
