import { createSignal, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { SecretValueField, type SecretValueFieldAction } from './secret-value-field'

function SecretValuePreview(props: {
  placeholder: string
  initialValue: string
  disabled: boolean
  fail: boolean
  external: boolean
}) {
  const [stored, setStored] = createSignal(false)
  const [action, setAction] = createSignal<SecretValueFieldAction>()
  return (
    <>
      <SecretValueField
        id="story-secret-value"
        ariaLabel="Demo token"
        placeholder={props.placeholder}
        initialValue={props.initialValue}
        title="Store demo token"
        disabled={props.disabled}
        actionPlacement={props.external ? 'external' : 'inline'}
        onSubmitAction={setAction}
        onSubmit={() => {
          setStored(!props.fail)
          return props.fail ? Promise.reject(new Error('The vault is locked.')) : Promise.resolve()
        }}
      />
      <Show when={props.external && action()}>
        <Button disabled={action()?.disabled()} onClick={() => action()?.invoke()}>
          Store token
        </Button>
      </Show>
      <Show when={stored()}>
        <p role="status">Demo value stored.</p>
      </Show>
    </>
  )
}

const meta = {
  title: 'UI/SecretValueField',
  component: SecretValuePreview,
  argTypes: {
    placeholder: { control: 'text' },
    initialValue: { control: 'text' },
    disabled: { control: 'boolean' },
    fail: { control: 'boolean' },
    external: { control: 'boolean' },
  },
  args: {
    placeholder: 'Enter demo token',
    initialValue: 'demo-token',
    disabled: false,
    fail: false,
    external: false,
  },
  render: (args) => (
    <Show when={{ value: args.initialValue }} keyed>
      {(seed) => <SecretValuePreview {...args} initialValue={seed.value} />}
    </Show>
  ),
} satisfies Meta<typeof SecretValuePreview>

export default meta
type Story = StoryObj<typeof meta>

export const InlineAction: Story = {}
export const ExternalAction: Story = { args: { external: true } }
export const Disabled: Story = { args: { disabled: true } }
export const RejectedSubmission: Story = {
  args: { fail: true },
  play: ({ canvasElement }) => {
    canvasElement.querySelector<HTMLButtonElement>('.ui-secret-value-field button')?.click()
  },
}
