import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import {
  createSecretChip,
  createSecretChipDamaged,
  createSecretChipUnresolved,
  type SecretChipVariant,
} from './secret-chip'

const titles = {
  resolved: (name: string) => `Stored secret: ${name}`,
  unresolved: () => 'Secret reference needs a value',
  damaged: (name: string, damage: string) => `${name}: ${damage}`,
}

function SecretChipPreview(props: { variant: SecretChipVariant; name: string; damage: string }) {
  let host!: HTMLSpanElement
  createEffect(() => {
    const elements = {
      resolved: () => createSecretChip(props.name, titles),
      unresolved: () => createSecretChipUnresolved(props.name, titles),
      damaged: () => createSecretChipDamaged(props.name, props.damage, titles),
    }
    const chip = elements[props.variant]()
    host.replaceChildren(chip)
    onCleanup(() => chip.remove())
  })
  return <span ref={host} />
}

const meta = {
  title: 'UI/SecretChip',
  component: SecretChipPreview,
  argTypes: {
    variant: { control: 'select', options: ['resolved', 'unresolved', 'damaged'] },
    name: { control: 'text' },
    damage: { control: 'text' },
  },
  args: { variant: 'resolved', name: 'Registry token', damage: 'Truncated, 8 of 32 bytes' },
} satisfies Meta<typeof SecretChipPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Resolved: Story = {}
export const Unresolved: Story = { args: { variant: 'unresolved', name: 'API token' } }
export const Damaged: Story = { args: { variant: 'damaged' } }
