import { createEffect, createSignal, onCleanup, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { SecretPicker } from './secret-picker'

type Vault = 'populated' | 'empty' | 'sealed' | 'uninitialized' | 'unavailable'

function SecretPickerPreview(props: { vault: Vault; offerStore: boolean; ariaLabel: string }) {
  let anchor!: HTMLDivElement
  let host!: HTMLDivElement
  let picker: SecretPicker | undefined
  const [feedback, setFeedback] = createSignal('')
  const entries = [
    { id: 'secrow:storybook-registry', name: 'Registry token' },
    { id: 'secrow:storybook-build', name: 'Build mirror key' },
  ]
  const open = () => picker?.open('insert', props.offerStore ? { value: 'demo-value' } : undefined)
  createEffect(() => {
    const vault = props.vault
    const offerStore = props.offerStore
    let sealed = vault === 'sealed'
    const instance = new SecretPicker(
      {
        status: () =>
          Promise.resolve({
            state: sealed ? 'sealed' : vault === 'uninitialized' ? 'uninitialized' : 'unsealed',
          }),
        list: () =>
          vault === 'unavailable'
            ? Promise.reject(new Error('Could not read the demo vault.'))
            : Promise.resolve(vault === 'empty' ? [] : entries),
        requestUnseal: () => {
          sealed = false
          return Promise.resolve()
        },
        requestSetup: () => {
          setFeedback('Vault setup requested.')
          return Promise.resolve(true)
        },
        requestCreate: (name) => {
          setFeedback(`Create requested for ${name || 'a new secret'}.`)
          return Promise.resolve(undefined)
        },
      },
      { onInsert: (name) => setFeedback(`Selected ${name}.`) },
      { listbox: props.ariaLabel },
      { anchor: () => anchor },
    )
    picker = instance
    instance.mount(host)
    void instance.open('insert', offerStore ? { value: 'demo-value' } : undefined)
    onCleanup(() => instance.destroy())
  })
  return (
    <div class="nocx-story-terminal">
      <div ref={anchor}>
        <Button onClick={() => void open()}>Open vault picker</Button>
      </div>
      <div ref={host} />
      <Show when={feedback()}>
        <p role="status">{feedback()}</p>
      </Show>
    </div>
  )
}

const meta = {
  title: 'UI/SecretPicker',
  component: SecretPickerPreview,
  argTypes: {
    vault: {
      control: 'select',
      options: ['populated', 'empty', 'sealed', 'uninitialized', 'unavailable'],
    },
    offerStore: { control: 'boolean' },
    ariaLabel: { control: 'text' },
  },
  args: { vault: 'populated', offerStore: false, ariaLabel: 'Demo vault secrets' },
} satisfies Meta<typeof SecretPickerPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Populated: Story = {}
export const EmptyVault: Story = { args: { vault: 'empty' } }
export const StoreOffer: Story = { args: { offerStore: true } }
export const SealedVault: Story = { args: { vault: 'sealed' } }
export const SetupOffer: Story = { args: { vault: 'uninitialized' } }
export const Unavailable: Story = { args: { vault: 'unavailable' } }
