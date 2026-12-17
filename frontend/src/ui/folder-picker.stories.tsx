import { createMemo, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { FolderPicker } from './folder-picker'

function FolderPickerPreview(props: { initialPath: string; empty: boolean; fail: boolean }) {
  const list = (path: string) => {
    if (props.fail) return Promise.reject(new Error('Permission denied'))
    return Promise.resolve({
      path,
      entries: props.empty
        ? []
        : [
            { name: 'projects', isDirectory: true },
            { name: 'notes.txt', isDirectory: false },
          ],
    })
  }
  const settings = createMemo(() => ({
    path: props.initialPath,
    empty: props.empty,
    fail: props.fail,
  }))
  return (
    <Show when={settings()} keyed>
      {(settings) => (
        <FolderPicker
          initialPath={settings.path}
          list={list}
          onResolve={() => {}}
          labels={{
            title: 'Choose a folder',
            cancel: 'Cancel',
            choose: 'Choose',
            folder: 'Folder',
            upOne: 'Up one level',
            contents: 'Contents',
            empty: 'Empty folder',
            go: 'Go',
            pathPlaceholder: 'Path',
            cannotOpenPath: (path) => `Cannot open ${path}`,
            closeAria: 'Close',
            closeTitle: 'Close',
          }}
        />
      )}
    </Show>
  )
}
const meta = {
  title: 'UI/FolderPicker',
  component: FolderPickerPreview,
  args: { initialPath: '/home', empty: false, fail: false },
  argTypes: {
    initialPath: { control: 'text' },
    empty: { control: 'boolean' },
    fail: { control: 'boolean' },
  },
} satisfies Meta<typeof FolderPickerPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const Empty: Story = { args: { empty: true } }
export const FailedListing: Story = { args: { fail: true } }
