// @vitest-environment jsdom
/**
 * The agent section's own tests (nocx-a62cl.12.2, ADR-anntnxdj decision 6;
 * regrouped for v0.9.1).
 *
 * What a person can do that they could not before: open Settings and SEE which
 * of the agents the assistant can run are on this computer, with the version
 * each reports and whether it says it can answer — and ask again after
 * installing one. On a connector that can answer, the model choice is the
 * kit's combobox inside that connector's own card.
 *
 * Asserted through the seam a person reaches: the page renders the rows the
 * backend answered, each readiness state in the product's own words, the read
 * happens when the section opens, and the refresh control re-asks with
 * `refresh: true` rather than showing a cached answer.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@solidjs/testing-library'
import { AgentInstalledSection } from './agent-installed-section'
import { setActiveLocale } from './i18n/locale-model'
import type { Agent } from './generated/agentRecords.detect'
import { RolesClient } from './roles-client'
import { Dispatcher } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import type { AgentRecordsClient } from './agent-records-client'
import type { AgentStatusResult } from './generated/agent.status'

const PI: Agent = {
  id: 'pi',
  displayName: 'pi',
  found: true,
  version: 'pi 1.5.2',
  readiness: 'ready',
}

const CLAUDE: Agent = {
  id: 'claude',
  displayName: 'Claude Code',
  found: false,
  version: '',
  readiness: 'not_installed',
}

function agent(readiness: Agent['readiness']): Agent {
  return {
    id: `agent-${readiness}`,
    displayName: `Agent ${readiness}`,
    found: readiness !== 'not_installed',
    version: readiness === 'not_installed' ? '' : `1.0.0-${readiness}`,
    readiness,
  }
}

function client(answer: { agents: Agent[] } = { agents: [CLAUDE, PI] }) {
  const detect = vi.fn().mockResolvedValue(answer)
  const catalogue = vi.fn().mockResolvedValue({ agents: [] })
  return { api: { detect, catalogue } as unknown as AgentRecordsClient, detect, catalogue }
}

function row(container: HTMLElement, id: string): HTMLElement {
  const found = container.querySelector<HTMLElement>(`[data-agent="${id}"]`)
  if (found === null) throw new Error(`no row for ${id}`)
  return found
}

describe('AgentInstalledSection', () => {
  afterEach(() => {
    cleanup()
    setActiveLocale('en')
  })

  it('lets a person choose the answering model inside its installed agent row', async () => {
    const { api, catalogue } = client()
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'pi/alpha', name: 'Alpha' }],
        },
      ],
    })
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    const call = vi.spyOn(dispatcher, 'call').mockImplementation((method, params) =>
      Promise.resolve({
        agentId: 'pi',
        roles: [
          {
            role: 'answering',
            model: method === 'roles.assign' ? (params as { model: string }).model : null,
          },
        ],
      }),
    )
    const view = render(() => (
      <AgentInstalledSection client={api} rolesClient={new RolesClient(dispatcher)} />
    ))
    const field = await screen.findByRole('combobox', { name: 'Answering' })
    expect(row(view.container, 'pi').contains(field)).toBe(true)
    fireEvent.focus(field)
    fireEvent.click(await screen.findByRole('option', { name: 'Alpha (pi/alpha)' }))
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith('roles.assign', {
        agentId: 'pi',
        role: 'answering',
        model: 'pi/alpha',
      }),
    )
    await waitFor(() =>
      expect(screen.getByRole<HTMLInputElement>('combobox').value).toBe('Alpha (pi/alpha)'),
    )
  })

  it('draws no model field for a connector that cannot answer, and never one agent’s choice in another’s card', async () => {
    // The regression: pi is ready with a saved model, Codex is not configured.
    // The Answering field belongs to the READY connector's card — a
    // not-configured one has no catalogue to choose from, and its card must
    // not inherit pi's saved model.
    const { api, catalogue } = client({
      agents: [{ ...PI, id: 'codex', displayName: 'Codex', readiness: 'installed' }, PI],
    })
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'pi/alpha', name: 'Alpha' }],
        },
        {
          id: 'codex',
          readiness: { state: 'not_configured', message: 'Configure a provider' },
          models: [],
        },
      ],
    })
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
      const agentId = (params as { agentId: string }).agentId
      const roles = [{ role: 'answering', model: agentId === 'pi' ? 'pi/alpha' : null }]
      return Promise.resolve({ agentId, roles })
    })
    const view = render(() => (
      <AgentInstalledSection client={api} rolesClient={new RolesClient(dispatcher)} />
    ))
    await waitFor(() => expect(row(view.container, 'pi').textContent).toContain('Ready'))

    // Exactly one model field, in pi's card.
    const fields = screen.getAllByRole('combobox')
    expect(fields).toHaveLength(1)
    expect(row(view.container, 'pi').contains(fields[0])).toBe(true)
    expect(row(view.container, 'codex').querySelector('input')).toBeNull()
    expect(row(view.container, 'codex').textContent).not.toContain('pi/alpha')
    expect(row(view.container, 'codex').textContent).toContain('Not configured')
  })

  it('offers the models of an agent whose default is not configured, so a working one can be chosen', async () => {
    // The blocked dead end of ALX-2605: pi's default model was refused while
    // the rest of its catalogue was fine, and the choice was hidden WITH the
    // readiness verdict — leaving the person nothing to choose. The row's
    // verdict and its catalogue are two facts and are drawn independently.
    const { api, catalogue } = client({ agents: [{ ...PI, readiness: 'installed' }] })
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'not_configured', message: 'Configure credentials' },
          models: [
            { id: 'shady2k-gateway/deepseek-v4.1-flash', name: 'DeepSeek 4.1 Flash' },
            { id: 'shady2k-gateway/GigaChat/GigaChat-4-708B-A41', name: 'GigaChat 4' },
          ],
        },
      ],
    })
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    const call = vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
      const agentId = (params as { agentId: string }).agentId
      const roles = [
        {
          role: 'answering',
          model: method === 'roles.assign' ? (params as { model: string }).model : null,
        },
      ]
      return Promise.resolve({ agentId, roles })
    })
    const view = render(() => (
      <AgentInstalledSection client={api} rolesClient={new RolesClient(dispatcher)} />
    ))
    const field = await screen.findByRole('combobox', { name: 'Answering' })
    expect(row(view.container, 'pi').contains(field)).toBe(true)
    expect(row(view.container, 'pi').textContent).toContain('Not configured')

    fireEvent.focus(field)
    fireEvent.click(
      await screen.findByRole('option', {
        name: 'GigaChat 4 (shady2k-gateway/GigaChat/GigaChat-4-708B-A41)',
      }),
    )
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith('roles.assign', {
        agentId: 'pi',
        role: 'answering',
        model: 'shady2k-gateway/GigaChat/GigaChat-4-708B-A41',
      }),
    )
  })

  it('lists every agent the backend answered, with its version and what it says about being ready', async () => {
    const { api, detect } = client()
    const view = render(() => <AgentInstalledSection client={api} />)

    await waitFor(() => expect(view.container.textContent).toContain('pi 1.5.2'))
    expect(detect).toHaveBeenCalledTimes(1)
    // Opening Settings asks for a fresh answer, not the one the backend already
    // gave: that is what makes a model added in pi appear without a detour
    // through the Refresh button (ALX-2605).
    expect(detect).toHaveBeenCalledWith(true)

    // Found: the name, the version the command printed, and the readiness its
    // own probe reported.
    const pi = row(view.container, 'pi')
    expect(pi.textContent).toContain('pi')
    expect(pi.textContent).toContain('pi 1.5.2')
    expect(pi.textContent).toContain('Ready')

    // Not found: the name, and the one word for it. No version, because there
    // is no command that could have printed one.
    const claude = row(view.container, 'claude')
    expect(claude.textContent).toContain('Claude Code')
    expect(claude.textContent).toContain('Not installed')
    expect(claude.textContent).not.toContain('pi 1.5.2')
  })

  it('draws an installed program with the kit’s green dot, in a row that does not pretend to open', async () => {
    // `installed` is the state between "not here" and "answered its probe":
    // the program is on disk and was found. A neutral dot made it read as a
    // fourth kind of absent, so the dot is the kit's `ok` tone.
    const { api } = client({ agents: [{ ...PI, readiness: 'installed' }, CLAUDE] })
    const view = render(() => <AgentInstalledSection client={api} />)
    await waitFor(() => expect(row(view.container, 'pi').textContent).toContain('Installed'))
    const status = row(view.container, 'pi').querySelector('.ui-record-row__status')
    expect(status?.getAttribute('data-tone')).toBe('ok')

    // A record, not a link: nothing about the row is clickable, so no row may
    // light up under the pointer. `data-static` is how CollectionRow says so.
    const rows = Array.from(view.container.querySelectorAll<HTMLElement>('[data-agent]'))
    expect(rows).toHaveLength(2)
    for (const wrapper of rows) {
      expect(wrapper.querySelector('[data-static="true"]')).not.toBeNull()
    }
  })

  it('marks what each row is: an assistant connector or a terminal agent', async () => {
    const { api, catalogue } = client()
    catalogue.mockResolvedValue({
      agents: [{ id: 'pi', readiness: { state: 'ready', message: '' }, models: [] }],
    })
    const view = render(() => <AgentInstalledSection client={api} />)
    await waitFor(() => expect(row(view.container, 'pi').textContent).toContain('Ready'))
    // The connector nocx speaks to, beside the programs it only launches.
    expect(row(view.container, 'pi').textContent).toContain('Assistant connector')
    expect(row(view.container, 'claude').textContent).toContain('Terminal agent')
    expect(row(view.container, 'claude').textContent).not.toContain('Assistant connector')
  })

  it("renders every readiness state in the product's own words", async () => {
    const words: [Agent['readiness'], string][] = [
      ['not_installed', 'Not installed'],
      ['installed', 'Installed'],
      ['ready', 'Ready'],
      ['not_ready', 'Not ready'],
      ['invalid', 'Not usable'],
      ['unknown', 'Could not tell'],
    ]
    for (const [readiness, text] of words) {
      const { api } = client({ agents: [agent(readiness)] })
      const view = render(() => <AgentInstalledSection client={api} />)
      await waitFor(() => expect(view.container.textContent).toContain(text))
      cleanup()
    }
  })

  it('draws no completion banner: the read state exists only while a read is in flight', async () => {
    const { api } = client()
    const view = render(() => <AgentInstalledSection client={api} />)
    await waitFor(() => expect(view.container.textContent).toContain('Ready'))
    // "Agent check complete." was a banner that said nothing the rows did not.
    expect(view.container.textContent).not.toContain('Agent check complete.')
    expect(view.container.querySelector('.ui-status-card')).toBeNull()
  })

  it('asks again with refresh when the refresh control is pressed, and shows the new answer', async () => {
    const detect = vi
      .fn()
      .mockResolvedValueOnce({ agents: [PI] })
      .mockResolvedValueOnce({ agents: [agent('not_installed')] })
    const api = {
      detect,
      catalogue: vi.fn().mockResolvedValue({ agents: [] }),
    } as unknown as AgentRecordsClient
    const view = render(() => <AgentInstalledSection client={api} />)

    await waitFor(() => expect(view.container.textContent).toContain('Ready'))
    expect(detect).toHaveBeenCalledTimes(1)
    expect(detect).toHaveBeenLastCalledWith(true)

    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))

    await waitFor(() => expect(detect).toHaveBeenCalledTimes(2))
    // `true`, not a second plain read: the backend caches the pass, so a
    // refresh that did not ask for one would redraw the answer that is already
    // on screen — which is what a person pressing it has just tried to escape.
    expect(detect).toHaveBeenLastCalledWith(true)
    await waitFor(() => expect(view.container.textContent).toContain('Not installed'))
    expect(view.container.textContent).not.toContain('Ready')
  })

  it.each([
    ['en', 'Refresh', 'Refreshing… Shown agents are from the previous result.'],
    ['ru', 'Обновить', 'Обновляем… Показаны агенты из предыдущего результата.'],
  ] as const)(
    'qualifies retained rows during refresh and clears the card when the read lands in %s',
    async (locale, refresh, refreshing) => {
      setActiveLocale(locale)
      let finish!: (answer: { agents: Agent[] }) => void
      const pending = new Promise<{ agents: Agent[] }>((resolve) => {
        finish = resolve
      })
      const detect = vi
        .fn()
        .mockResolvedValueOnce({ agents: [PI] })
        .mockReturnValueOnce(pending)
      const view = render(() => (
        <AgentInstalledSection
          client={
            {
              detect,
              catalogue: vi.fn().mockResolvedValue({ agents: [] }),
            } as unknown as AgentRecordsClient
          }
        />
      ))
      await waitFor(() => expect(view.container.textContent).toContain(PI.version))

      fireEvent.click(screen.getByRole('button', { name: refresh }))
      await waitFor(() =>
        expect(
          screen.getAllByRole('status').some((status) => status.textContent === refreshing),
        ).toBe(true),
      )
      expect(screen.getByRole('list').getAttribute('aria-busy')).toBe('true')
      expect(row(view.container, 'pi').textContent).toContain(PI.version)
      expect(screen.getByRole<HTMLButtonElement>('button', { name: refresh }).disabled).toBe(true)

      finish({ agents: [CLAUDE] })
      await waitFor(() => expect(screen.getByRole('list').getAttribute('aria-busy')).toBe('false'))
      // The card goes when the read lands; there is no completion sentence to
      // replace it.
      expect(view.container.querySelector('.ui-status-card')).toBeNull()
      expect(view.container.textContent).not.toContain(PI.version)
      expect(row(view.container, 'claude').textContent).toContain(CLAUDE.displayName)
    },
  )

  it('says why a refresh failed and keeps the answer it already had', async () => {
    const detect = vi
      .fn()
      .mockResolvedValueOnce({ agents: [PI] })
      .mockRejectedValueOnce(new Error('the login shell /bin/bash exited: exit status 1'))
    const api = {
      detect,
      catalogue: vi.fn().mockResolvedValue({ agents: [] }),
    } as unknown as AgentRecordsClient
    const view = render(() => <AgentInstalledSection client={api} />)

    await waitFor(() => expect(view.container.textContent).toContain('Ready'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))

    // The reason, in the kit's danger card: a read that could not happen is
    // not "nothing is installed", and drawing that over the answer already on
    // screen would be the silent degrade AGENTS.md names.
    await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('exit status 1'))
    expect(view.container.querySelector('.ui-status-card[data-tone="danger"]')).not.toBeNull()
    expect(view.container.textContent).toContain('Ready')
  })
})

describe('connector catalogue in Settings', () => {
  afterEach(() => {
    cleanup()
    setActiveLocale('en')
  })

  it.each([
    ['en', 'Ready', 'Not configured', '2 models available', 'Configure a provider'],
    ['ru', 'Готов', 'Не настроен', 'Доступны 2 модели', 'Configure a provider'],
  ] as const)(
    'uses connector readiness and counts its models in %s, never dumping the catalogue',
    async (locale, ready, notConfigured, count, message) => {
      setActiveLocale(locale)
      const { api, catalogue } = client({ agents: [{ ...PI, readiness: 'installed' }, CLAUDE] })
      catalogue
        .mockResolvedValueOnce({
          agents: [
            {
              id: 'pi',
              readiness: { state: 'ready', message: '' },
              models: [
                { id: 'fake/e2e-model', name: 'E2E model' },
                { id: 'fake/other-model', name: 'Other model' },
              ],
            },
          ],
        })
        .mockResolvedValueOnce({
          agents: [
            {
              id: 'pi',
              readiness: { state: 'not_configured', message },
              models: [{ id: 'hidden-model', name: 'Hidden model' }],
            },
          ],
        })
      const view = render(() => <AgentInstalledSection client={api} />)
      await waitFor(() => expect(row(view.container, 'pi').textContent).toContain(count))
      expect(row(view.container, 'pi').textContent).toContain(ready)
      // No dump: the catalogue's ids and names are the combobox's options,
      // not a printed list in the row.
      expect(row(view.container, 'pi').textContent).not.toContain('fake/e2e-model')
      expect(row(view.container, 'pi').textContent).not.toContain('E2E model')
      expect(row(view.container, 'pi').textContent).not.toContain(
        locale === 'en' ? 'Models available to this agent:' : 'Модели, доступные этому агенту:',
      )
      expect(catalogue).toHaveBeenLastCalledWith(true)
      fireEvent.click(
        screen.getByRole('button', { name: locale === 'en' ? 'Refresh' : 'Обновить' }),
      )
      await waitFor(() => expect(row(view.container, 'pi').textContent).toContain(notConfigured))
      expect(row(view.container, 'pi').textContent).toContain(message)
      expect(row(view.container, 'pi').textContent).not.toContain('hidden-model')
      expect(row(view.container, 'pi').textContent).not.toContain('Hidden model')
      expect(catalogue).toHaveBeenLastCalledWith(true)
    },
  )

  it.each([
    [
      'en',
      'Only tools reached through the nocx bridge follow nocx approval rules; this agent’s built-in tools and its own MCP servers are not governed by them.',
    ],
    [
      'ru',
      'Правилам подтверждения nocx следуют только инструменты, полученные через мост nocx; встроенные инструменты этого агента и его собственные MCP-серверы им не подчиняются.',
    ],
  ] as const)(
    'states the tool boundary in Settings when a connector keeps built-in tools in %s',
    async (locale, warning) => {
      setActiveLocale(locale)
      const { api, catalogue } = client({
        agents: [PI, { ...PI, id: 'codex', displayName: 'Codex', readiness: 'installed' }],
      })
      catalogue.mockResolvedValue({
        agents: [
          {
            id: 'pi',
            readiness: { state: 'ready', message: '' },
            models: [{ id: 'pi/alpha', name: 'Alpha' }],
            toolBoundary: 'nocx_tools_only',
          },
          {
            id: 'codex',
            readiness: { state: 'ready', message: '' },
            models: [{ id: 'codex/astra', name: 'Astra' }],
            toolBoundary: 'nocx_tools_by_instruction',
          },
        ],
      })
      const view = render(() => <AgentInstalledSection client={api} />)
      await waitFor(() => expect(row(view.container, 'codex').textContent).toContain(warning))
      expect(row(view.container, 'pi').textContent).not.toContain(warning)
    },
  )

  /**
   * `not_installed` is a typed state, and the row words it itself: the
   * backend's one fixed sentence for it rendered raw beside a Russian status
   * dot (ALX-3739). A `not_configured` message is a diagnosis and stays the
   * backend's — that is the case just above, asserted in both locales.
   */
  it.each([
    ['en', 'pi', 'pi', 'Install pi to use this agent.'],
    ['ru', 'pi', 'pi', 'Установите pi, чтобы использовать этого агента.'],
    ['en', 'omp', 'omp', 'Install omp to use this agent.'],
    ['ru', 'omp', 'omp', 'Установите omp, чтобы использовать этого агента.'],
  ] as const)(
    'words the not-installed %s connector in %s',
    async (locale, id, displayName, sentence) => {
      setActiveLocale(locale)
      const { api, catalogue } = client({
        agents: [{ id, displayName, found: false, version: '', readiness: 'not_installed' }],
      })
      catalogue.mockResolvedValue({
        agents: [
          {
            id,
            readiness: { state: 'not_installed', message: `Install ${id} to use this agent.` },
            models: [],
          },
        ],
      })
      const view = render(() => <AgentInstalledSection client={api} />)
      await waitFor(() => expect(row(view.container, id).textContent).toContain(sentence))
      if (locale === 'ru') {
        expect(row(view.container, id).textContent).not.toContain(
          `Install ${id} to use this agent.`,
        )
      }
      if (id === 'omp') {
        expect(row(view.container, id).textContent).not.toContain('pi')
      }
    },
  )

  it('switches the active answering agent through roles.assign and updates the badge', async () => {
    const omp: Agent = {
      id: 'omp',
      displayName: 'omp',
      found: true,
      version: 'omp 19.7.0',
      readiness: 'ready',
    }
    const { api, catalogue } = client({ agents: [PI, omp] })
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'pi/alpha', name: 'Alpha' }],
        },
        {
          id: 'omp',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'omp/beta', name: 'Beta' }],
        },
      ],
    })
    let activeAgent = 'pi'
    const stored: Record<string, string | null> = { pi: 'pi/alpha', omp: 'omp/beta' }
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    const call = vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
      if (method === 'roles.list') {
        const agentId = (params as { agentId: string }).agentId
        return Promise.resolve({
          agentId,
          roles: [{ role: 'answering', model: stored[agentId] ?? null }],
        })
      }
      if (method === 'roles.assign') {
        const p = params as { agentId: string; model: string | null }
        activeAgent = p.agentId
        stored[p.agentId] = p.model
        return Promise.resolve({
          agentId: p.agentId,
          roles: [{ role: 'answering', model: p.model }],
        })
      }
      return Promise.resolve({
        answering: {
          ready: true,
          reason: null,
          agentId: activeAgent,
          model: stored[activeAgent] ?? null,
        },
        message: null,
      })
    })
    const agentApi = {
      status: () => dispatcher.call('agent.status', {}),
    } as unknown as import('./agent').AgentClient
    const view = render(() => (
      <AgentInstalledSection
        client={api}
        rolesClient={new RolesClient(dispatcher)}
        agentClient={agentApi}
      />
    ))
    const hasAnsweringBadge = (id: string) =>
      Array.from(row(view.container, id).querySelectorAll('.ui-badge')).some(
        (el) => el.textContent === 'Answering',
      )
    await waitFor(() => expect(hasAnsweringBadge('pi')).toBe(true))
    const useOmp = await waitFor(() => {
      const button = row(view.container, 'omp').querySelector('button')
      expect(button?.textContent).toBe('Use for answering')
      return button!
    })
    fireEvent.click(useOmp)
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith('roles.assign', {
        agentId: 'omp',
        role: 'answering',
        model: 'omp/beta',
      }),
    )
    await waitFor(() => expect(hasAnsweringBadge('omp')).toBe(true))
    await waitFor(() =>
      expect(row(view.container, 'pi').querySelector('button')?.textContent).toBe(
        'Use for answering',
      ),
    )
  })

  it('waits out a status read already in flight before adopting the post-assign answer', async () => {
    const omp: Agent = {
      id: 'omp',
      displayName: 'omp',
      found: true,
      version: 'omp 19.7.0',
      readiness: 'ready',
    }
    const { api, catalogue } = client({ agents: [PI, omp] })
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'pi/alpha', name: 'Alpha' }],
        },
        {
          id: 'omp',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'omp/beta', name: 'Beta' }],
        },
      ],
    })
    let activeAgent = 'pi'
    const stored: Record<string, string | null> = { pi: 'pi/alpha', omp: 'omp/beta' }
    const statusOf = (agentId: string): AgentStatusResult => ({
      answering: { ready: true, reason: null, agentId, model: stored[agentId] ?? null },
      message: null,
    })
    let released = false
    let release!: () => void
    const blocked = new Promise<void>((resolve) => {
      release = () => {
        released = true
        resolve()
      }
    })
    const stale = blocked.then(() => statusOf('pi'))
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
      if (method === 'roles.list') {
        const agentId = (params as { agentId: string }).agentId
        return Promise.resolve({
          agentId,
          roles: [{ role: 'answering', model: stored[agentId] ?? null }],
        })
      }
      if (method === 'roles.assign') {
        const p = params as { agentId: string; model: string | null }
        activeAgent = p.agentId
        stored[p.agentId] = p.model
        return Promise.resolve({
          agentId: p.agentId,
          roles: [{ role: 'answering', model: p.model }],
        })
      }
      return released ? Promise.resolve(statusOf(activeAgent)) : stale
    })
    const agentApi = {
      status: () => dispatcher.call('agent.status', {}),
    } as unknown as import('./agent').AgentClient
    const view = render(() => (
      <AgentInstalledSection
        client={api}
        rolesClient={new RolesClient(dispatcher)}
        agentClient={agentApi}
      />
    ))
    const field = await waitFor(() => {
      const input = row(view.container, 'omp').querySelector('input')
      expect(input).not.toBeNull()
      return input!
    })
    fireEvent.focus(field)
    fireEvent.click(await screen.findByRole('option', { name: 'Beta (omp/beta)' }))
    // The field reflects the saved role only after roles.assign resolved and
    // the section has started its post-assign status read.
    await waitFor(() => expect(field.value).toBe('Beta (omp/beta)'))
    release()
    const hasAnsweringBadge = (id: string) =>
      Array.from(row(view.container, id).querySelectorAll('.ui-badge')).some(
        (el) => el.textContent === 'Answering',
      )
    await waitFor(() => expect(hasAnsweringBadge('omp')).toBe(true))
  })

  it('blocks a second answering write while the model save is pending', async () => {
    const omp: Agent = {
      id: 'omp',
      displayName: 'omp',
      found: true,
      version: 'omp 19.7.0',
      readiness: 'ready',
    }
    const { api, catalogue } = client({ agents: [PI, omp] })
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'pi/alpha', name: 'Alpha' }],
        },
        {
          id: 'omp',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'omp/beta', name: 'Beta' }],
        },
      ],
    })
    let activeAgent = 'pi'
    const stored: Record<string, string | null> = { pi: 'pi/alpha', omp: null }
    let finishSave!: () => void
    const pending = new Promise<void>((resolve) => {
      finishSave = resolve
    })
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    const call = vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
      if (method === 'roles.list') {
        const agentId = (params as { agentId: string }).agentId
        return Promise.resolve({
          agentId,
          roles: [{ role: 'answering', model: stored[agentId] ?? null }],
        })
      }
      if (method === 'roles.assign') {
        const p = params as { agentId: string; model: string | null }
        return pending.then(() => {
          activeAgent = p.agentId
          stored[p.agentId] = p.model
          return { agentId: p.agentId, roles: [{ role: 'answering', model: p.model }] }
        })
      }
      return Promise.resolve({
        answering: {
          ready: true,
          reason: null,
          agentId: activeAgent,
          model: stored[activeAgent] ?? null,
        },
        message: null,
      })
    })
    const agentApi = {
      status: () => dispatcher.call('agent.status', {}),
    } as unknown as import('./agent').AgentClient
    const view = render(() => (
      <AgentInstalledSection
        client={api}
        rolesClient={new RolesClient(dispatcher)}
        agentClient={agentApi}
      />
    ))
    const hasAnsweringBadge = (id: string) =>
      Array.from(row(view.container, id).querySelectorAll('.ui-badge')).some(
        (el) => el.textContent === 'Answering',
      )
    await waitFor(() => expect(hasAnsweringBadge('pi')).toBe(true))
    const useOmp = await waitFor(() => {
      const button = row(view.container, 'omp').querySelector('button')
      expect(button?.textContent).toBe('Use for answering')
      return button!
    })
    const field = row(view.container, 'omp').querySelector('input')!
    fireEvent.focus(field)
    fireEvent.click(await screen.findByRole('option', { name: 'Beta (omp/beta)' }))
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith('roles.assign', {
        agentId: 'omp',
        role: 'answering',
        model: 'omp/beta',
      }),
    )
    expect(useOmp.disabled).toBe(true)
    fireEvent.click(useOmp)
    expect(call.mock.calls.filter(([method]) => method === 'roles.assign')).toHaveLength(1)
    finishSave()
    await waitFor(() => expect(hasAnsweringBadge('omp')).toBe(true))
    await waitFor(() =>
      expect(row(view.container, 'pi').querySelector('button')?.textContent).toBe(
        'Use for answering',
      ),
    )
  })

  it('does not send model: null while omp’s roles.list is still pending', async () => {
    const omp: Agent = {
      id: 'omp',
      displayName: 'omp',
      found: true,
      version: 'omp 19.7.0',
      readiness: 'ready',
    }
    const { api, catalogue } = client({ agents: [PI, omp] })
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'pi/alpha', name: 'Alpha' }],
        },
        {
          id: 'omp',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'omp/beta', name: 'Beta' }],
        },
      ],
    })
    let finishOmp!: (value: {
      agentId: string
      roles: { role: string; model: string | null }[]
    }) => void
    const pendingOmp = new Promise<{
      agentId: string
      roles: { role: string; model: string | null }[]
    }>((resolve) => {
      finishOmp = resolve
    })
    const stored: Record<string, string | null> = { pi: 'pi/alpha', omp: 'omp/beta' }
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    const call = vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
      if (method === 'roles.list') {
        const agentId = (params as { agentId: string }).agentId
        if (agentId === 'omp') return pendingOmp
        return Promise.resolve({ agentId, roles: [{ role: 'answering', model: stored[agentId] }] })
      }
      if (method === 'roles.assign') {
        const p = params as { agentId: string; model: string | null }
        stored[p.agentId] = p.model
        return Promise.resolve({
          agentId: p.agentId,
          roles: [{ role: 'answering', model: p.model }],
        })
      }
      return Promise.resolve({
        answering: { ready: true, reason: null, agentId: 'pi', model: stored.pi },
        message: null,
      })
    })
    const agentApi = {
      status: () => dispatcher.call('agent.status', {}),
    } as unknown as import('./agent').AgentClient
    const view = render(() => (
      <AgentInstalledSection
        client={api}
        rolesClient={new RolesClient(dispatcher)}
        agentClient={agentApi}
      />
    ))
    await waitFor(() => expect(row(view.container, 'omp').textContent).toContain('Ready'))
    // omp's list has not answered: no button may send an unknown model as null.
    expect(row(view.container, 'omp').querySelector('button')).toBeNull()
    finishOmp({ agentId: 'omp', roles: [{ role: 'answering', model: 'omp/beta' }] })
    const useOmp = await waitFor(() => {
      const button = row(view.container, 'omp').querySelector('button')
      expect(button?.textContent).toBe('Use for answering')
      return button!
    })
    fireEvent.click(useOmp)
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith('roles.assign', {
        agentId: 'omp',
        role: 'answering',
        model: 'omp/beta',
      }),
    )
  })

  it('keeps the saved model on a roles.list failure and admits no write until retry succeeds', async () => {
    const omp: Agent = {
      id: 'omp',
      displayName: 'omp',
      found: true,
      version: 'omp 19.7.0',
      readiness: 'ready',
    }
    const { api, catalogue } = client({ agents: [PI, omp] })
    catalogue.mockResolvedValue({
      agents: [
        {
          id: 'pi',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'pi/alpha', name: 'Alpha' }],
        },
        {
          id: 'omp',
          readiness: { state: 'ready', message: '' },
          models: [{ id: 'omp/beta', name: 'Beta' }],
        },
      ],
    })
    const stored: Record<string, string | null> = { pi: 'pi/alpha', omp: 'omp/beta' }
    let failList = true
    const dispatcher = new Dispatcher(fixedEndpoint(9876))
    const call = vi.spyOn(dispatcher, 'call').mockImplementation((method, params) => {
      if (method === 'roles.list') {
        const agentId = (params as { agentId: string }).agentId
        if (agentId === 'omp' && failList) return Promise.reject(new Error('roles unavailable'))
        return Promise.resolve({ agentId, roles: [{ role: 'answering', model: stored[agentId] }] })
      }
      if (method === 'roles.assign') {
        const p = params as { agentId: string; model: string | null }
        stored[p.agentId] = p.model
        return Promise.resolve({
          agentId: p.agentId,
          roles: [{ role: 'answering', model: p.model }],
        })
      }
      return Promise.resolve({
        answering: { ready: true, reason: null, agentId: 'pi', model: stored.pi },
        message: null,
      })
    })
    const agentApi = {
      status: () => dispatcher.call('agent.status', {}),
    } as unknown as import('./agent').AgentClient
    const view = render(() => (
      <AgentInstalledSection
        client={api}
        rolesClient={new RolesClient(dispatcher)}
        agentClient={agentApi}
      />
    ))
    await waitFor(() =>
      expect(row(view.container, 'omp').textContent).toContain('roles unavailable'),
    )
    expect(screen.queryByRole('button', { name: 'Use for answering' })).toBeNull()
    expect(call).not.toHaveBeenCalledWith('roles.assign', expect.anything())
    expect(stored.omp).toBe('omp/beta')

    failList = false
    fireEvent.click(row(view.container, 'omp').querySelector('[role="alert"] button')!)
    const useOmp = await waitFor(() => {
      const button = row(view.container, 'omp').querySelector('button')
      expect(button?.textContent).toBe('Use for answering')
      return button!
    })
    fireEvent.click(useOmp)
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith('roles.assign', {
        agentId: 'omp',
        role: 'answering',
        model: 'omp/beta',
      }),
    )
  })

  it('reports a catalogue failure and retains the previous connector facts', async () => {
    const { api, catalogue } = client()
    catalogue
      .mockResolvedValueOnce({
        agents: [
          {
            id: 'pi',
            readiness: { state: 'ready', message: '' },
            models: [{ id: 'fake/e2e-model', name: 'E2E model' }],
          },
        ],
      })
      .mockRejectedValueOnce(new Error('catalogue unavailable'))
    const view = render(() => <AgentInstalledSection client={api} />)
    await waitFor(() => expect(row(view.container, 'pi').textContent).toContain('Ready'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() =>
      expect(screen.getByRole('alert').textContent).toContain('catalogue unavailable'),
    )
    expect(row(view.container, 'pi').textContent).toContain('Ready')
  })
})
