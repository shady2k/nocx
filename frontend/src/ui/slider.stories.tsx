import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Slider } from './slider'

const meta = {
  title: 'UI/Slider',
  component: Slider,
  parameters: {
    docs: {
      description: {
        component: 'Range slider with an always-visible readout and commit callback.',
      },
    },
  },
  argTypes: {
    ariaLabel: { control: 'text' },
    unit: { control: 'text' },
    disabled: { control: 'boolean' },
  },
  args: {
    value: 60,
    min: 0,
    max: 100,
    step: 1,
    unit: '%',
    ariaLabel: 'Terminal opacity',
    disabled: false,
    onInput: () => undefined,
  },
} satisfies Meta<typeof Slider>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Disabled: Story = {
  args: { disabled: true },
}
