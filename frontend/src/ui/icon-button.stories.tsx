import { createEffect, createSignal, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { IconButton, type IconButtonProps } from './icon-button'
import { createIconButton } from './icon-button-element'
import { iconElement, PlusIcon } from './icons'

const meta = {
  title: 'UI/IconButton',
  component: IconButton,
  parameters: {
    docs: {
      description: {
        component: 'Icon-only action control; requires an accessible label and a real kit icon.',
      },
    },
  },
  argTypes: {
    size: { control: 'select', options: ['xs', 'sm', 'md', 'lg'] },
    appearance: { control: 'select', options: ['default', 'primary', 'submit'] },
    tone: { control: 'select', options: [undefined, 'danger'] },
    disabled: { control: 'boolean' },
    selected: { control: 'boolean' },
    square: { control: 'boolean' },
    railIndicator: { control: 'boolean' },
    ariaLabel: { control: 'text' },
    title: { control: 'text' },
  },
  args: {
    ariaLabel: 'Add connection',
    title: 'Add connection',
    size: 'md',
    disabled: false,
    selected: false,
    square: false,
    railIndicator: false,
    onClick: () => undefined,
    children: undefined,
  },
  render: (args) => (
    <IconButton {...args}>
      <PlusIcon />
    </IconButton>
  ),
} satisfies Meta<typeof IconButton>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Primary: Story = {
  args: { appearance: 'primary', ariaLabel: 'Submit', title: 'Submit' },
}

export const RailSelected: Story = {
  args: { size: 'lg', selected: true, railIndicator: true, ariaLabel: 'Terminal view' },
}

function ImperativeIconButton(props: IconButtonProps) {
  let host!: HTMLSpanElement
  const [count, setCount] = createSignal(0)
  createEffect(() => {
    const button = createIconButton({
      ariaLabel: props.ariaLabel,
      title: props.title,
      icon: () => iconElement(PlusIcon),
      size: props.size,
      appearance: props.appearance,
      tone: props.tone,
      disabled: props.disabled,
      selected: props.selected,
      square: props.square,
      railIndicator: props.railIndicator,
      onClick: () => setCount((previous) => previous + 1),
    })
    host.replaceChildren(button)
    onCleanup(() => button.remove())
  })
  return (
    <div class="nocx-story-row">
      <span ref={host} />
      <output>Activations: {count()}</output>
    </div>
  )
}

export const Imperative: Story = {
  render: (args) => <ImperativeIconButton {...args} />,
}
