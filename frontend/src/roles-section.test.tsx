// @vitest-environment jsdom
/**
 * The per-agent model choice, through the seam a person reaches: one
 * combobox labelled Answering, filled from the agent's own catalogue, and a
 * write that carries the agent's id with the chosen model.
 */
import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@solidjs/testing-library'
import { RolesSection } from './roles-section'
import { RolesClient } from './roles-client'
import { Dispatcher } from './dispatcher'
import { fixedEndpoint } from './endpoint'

afterEach(cleanup)

function mount(
  model: string | null = null,
  models = [
    { id: 'pi/a', name: 'Alpha' },
    { id: 'pi/b', name: 'Beta' },
  ],
  roles: { role: string; model: string | null }[] = [{ role: 'answering', model }],
) {
  const dispatcher = new Dispatcher(fixedEndpoint(9876))
  // The wire's answer is the ROLE LIST the backend holds, so the mock holds
  // one too. A mock that answered a fixed single role could not show that the
  // surface refuses to draw the three the backend really sends, which is the
  // whole of the stub-hiding behaviour (its first draft passed against a
  // surface that would have drawn all four).
  let wire = roles.map((row) => ({ ...row }))
  const call = vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
    if (method === 'roles.assign') {
      const assign = params as { role: string; model: string | null }
      wire = wire.map((row) =>
        row.role === assign.role ? { role: row.role, model: assign.model } : row,
      )
    }
    return Promise.resolve({ agentId: 'pi', roles: wire })
  })
  render(() => <RolesSection client={new RolesClient(dispatcher)} agentId="pi" models={models} />)
  return { call, served: () => wire }
}

/** Focus opens the bound list; the option is a real option in the kit's list. */
async function choose(name: string): Promise<void> {
  const input = await screen.findByRole('combobox', { name: 'Answering' })
  fireEvent.focus(input)
  const option = await screen.findByRole('option', { name })
  fireEvent.click(option)
}

it('offers the agent catalogue and writes the selected model with its agent', async () => {
  const { call } = mount()
  const field = await screen.findByRole('combobox', { name: 'Answering' })
  expect((field as HTMLInputElement).disabled).toBe(false)
  await choose('Beta (pi/b)')
  await vi.waitFor(() =>
    expect(call).toHaveBeenCalledWith('roles.assign', {
      agentId: 'pi',
      role: 'answering',
      model: 'pi/b',
    }),
  )
  await vi.waitFor(() =>
    expect(screen.getByRole<HTMLInputElement>('combobox').value).toBe('Beta (pi/b)'),
  )
})

it('clears the choice back to the agent default', async () => {
  const { call } = mount('pi/a')
  await screen.findByRole('combobox', { name: 'Answering' })
  await choose('Agent default')
  await vi.waitFor(() =>
    expect(call).toHaveBeenCalledWith('roles.assign', {
      agentId: 'pi',
      role: 'answering',
      model: null,
    }),
  )
})

it('reports a removed model without replacing or writing it', async () => {
  const { call } = mount('pi/gone')
  await screen.findByRole('alert')
  expect(screen.getByRole('alert').textContent).toContain('pi/gone')
  expect(screen.getByRole<HTMLInputElement>('combobox').value).toBe('pi/gone')
  expect(call).toHaveBeenCalledTimes(1)
})

it('allows clearing a removed model even when the catalogue is empty', async () => {
  const { call } = mount('pi/gone', [])
  await choose('Agent default')
  await vi.waitFor(() =>
    expect(call).toHaveBeenCalledWith('roles.assign', {
      agentId: 'pi',
      role: 'answering',
      model: null,
    }),
  )
})

it('says when the agent cannot offer a model picker', async () => {
  mount(null, [])
  const field = await screen.findByRole('combobox', { name: 'Answering' })
  expect((field as HTMLInputElement).disabled).toBe(false)
  expect(
    screen.getByText('This agent does not offer model choices. It uses its own default.'),
  ).toBeTruthy()
})

it('draws only the role this version uses, never the three declared stubs', async () => {
  const { served } = mount(
    null,
    [{ id: 'pi/a', name: 'Alpha' }],
    [
      { role: 'answering', model: null },
      { role: 'classifier', model: null },
      { role: 'summarizing', model: null },
      { role: 'auditing', model: null },
    ],
  )
  await screen.findByRole('combobox', { name: 'Answering' })
  // The wire really carried all four roles — otherwise the assertion below is
  // a statement about a list the page never received.
  expect(served().map((row) => row.role)).toEqual([
    'answering',
    'classifier',
    'summarizing',
    'auditing',
  ])
  // One live role, no dead controls and no "declared for a future feature"
  // sentence: a role with no consumer is not a choice a person can make.
  expect(document.querySelectorAll('[data-role]')).toHaveLength(1)
  for (const stub of ['classifier', 'summarizing', 'auditing']) {
    expect(document.querySelector(`[data-role="${stub}"]`)).toBeNull()
  }
  expect(screen.queryByText(/Declared for a future feature/)).toBeNull()
})

it('keeps the saved model visible when a write fails and reports the failure', async () => {
  const dispatcher = new Dispatcher(fixedEndpoint(9876))
  vi.spyOn(dispatcher, 'call').mockImplementation((method) =>
    method === 'roles.assign'
      ? Promise.reject(new Error('store unavailable'))
      : Promise.resolve({ agentId: 'pi', roles: [{ role: 'answering', model: 'pi/a' }] }),
  )
  render(() => (
    <RolesSection
      client={new RolesClient(dispatcher)}
      agentId="pi"
      models={[
        { id: 'pi/a', name: 'Alpha' },
        { id: 'pi/b', name: 'Beta' },
      ]}
    />
  ))
  await screen.findByRole('combobox', { name: 'Answering' })
  await choose('Beta (pi/b)')
  await screen.findByRole('alert')
  expect(screen.getByRole('alert').textContent).toContain('store unavailable')
  await vi.waitFor(() =>
    expect(screen.getByRole<HTMLInputElement>('combobox').value).toBe('Alpha (pi/a)'),
  )
})
