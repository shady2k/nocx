// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { figProvider, type FigSpecCorpus } from './fig-provider'
import { CompletionController } from './controller'
import type { CompletionDropdown } from '../ui/completion-dropdown'
import type { SuggestBatch, SuggestContext, SuggestionProvider } from './providers'
import type { Candidate } from './candidate'

const TEST_CORPUS: FigSpecCorpus = {
  schemaVersion: 1,
  source: 'withfig/autocomplete',
  commit: 'aef52acff84c45edde61ae610cc2c964802b9a38',
  license: 'MIT',
  commands: {
    git: {
      description: 'The stupid content tracker',
      options: [{ names: ['-v', '--version'], description: 'Show version' }],
      subcommands: {
        commit: {
          description: 'Record changes to the repository',
          options: [
            { names: ['-a', '--all'], description: 'Stage all modified files' },
            { names: ['--amend'], description: 'Replace the tip of the current branch' },
          ],
        },
        status: {
          description: 'Show the working tree status',
        },
      },
    },
  },
}

function makeCtx(doc: string, from: number, to: number): SuggestContext {
  return {
    doc,
    token: { text: doc.slice(from, to), from, to },
    position: 'argument',
    isLocal: true,
    cwd: '/work',
    host: '',
  }
}

describe('figProvider', () => {
  it('returns flags and descriptions for a nested subcommand', async () => {
    const provider = figProvider({ loadCorpus: () => Promise.resolve(TEST_CORPUS) })
    const batch = await provider.suggest(
      makeCtx('git commit --a', 11, 14),
      new AbortController().signal,
    )
    expect(batch.emptyReason).toBeUndefined()
    expect(batch.truncated).toBeUndefined()
    expect(
      batch.candidates.map((c) => ({
        id: c.id,
        insertText: c.insertText,
        description: c.description,
      })),
    ).toEqual([
      { id: 'fig:--all', insertText: '--all', description: 'Stage all modified files' },
      {
        id: 'fig:--amend',
        insertText: '--amend',
        description: 'Replace the tip of the current branch',
      },
    ])
    expect(batch.candidates.every((c) => c.source === 'spec' && !c.eligibleForGhostText)).toBe(true)
  })

  it('returns subcommands for non-flag tokens without failing on unknown commands', async () => {
    const provider = figProvider({ loadCorpus: () => Promise.resolve(TEST_CORPUS) })
    const sub = await provider.suggest(makeCtx('git st', 4, 6), new AbortController().signal)
    expect(sub.candidates.map((c) => c.insertText)).toEqual(['status'])
    expect(sub.candidates[0].description).toBe('Show the working tree status')

    const unknown = await provider.suggest(
      makeCtx('nonexistent --f', 12, 15),
      new AbortController().signal,
    )
    expect(unknown.candidates).toEqual([])
    expect(unknown.emptyReason).toBeUndefined()
  })

  it('returns empty when aborted before corpus finishes loading', async () => {
    const ac = new AbortController()
    const provider = figProvider({
      loadCorpus: () => {
        ac.abort()
        return Promise.resolve(TEST_CORPUS)
      },
    })
    const batch = await provider.suggest(makeCtx('git commit --', 11, 13), ac.signal)
    expect(batch.candidates).toEqual([])
  })

  it('loads the real generated static JSON asset lazily with no network', async () => {
    const provider = figProvider()
    const batch = await provider.suggest(
      makeCtx('git commit --a', 11, 14),
      new AbortController().signal,
    )
    expect(batch.candidates.some((c) => c.insertText === '--all')).toBe(true)
  })
})

describe('figProvider in CompletionController', () => {
  it('merges live shell answer with static fig description and keeps accepted insertion stable after late live batch', async () => {
    let doc = 'git commit --a'
    let caret = doc.length
    let shownRows: Array<{ id: string; displayText: string; description?: string }> = []
    let isOpen = false
    const dropdown = {
      root: document.createElement('div'),
      get isOpen() {
        return isOpen
      },
      mount() {},
      show(rows: Array<{ id: string; displayText: string; description?: string }>) {
        shownRows = rows
        isOpen = true
      },
      showEmpty() {
        shownRows = []
        isOpen = true
      },
      hide() {
        isOpen = false
      },
      destroy() {},
    } as unknown as CompletionDropdown

    let resolveLateLive!: (batch: SuggestBatch) => void
    const liveProvider: SuggestionProvider = {
      id: 'shell',
      targetId: 'shell',
      applicable: () => true,
      suggest: () =>
        new Promise<SuggestBatch>((resolve) => {
          resolveLateLive = resolve
        }),
    }
    const fig = figProvider({ loadCorpus: () => Promise.resolve(TEST_CORPUS) })

    const controller = new CompletionController({
      providers: [liveProvider, fig],
      dropdown,
      env: () => ({ isLocal: true, cwd: '/work', host: '' }),
      queryDebounceMs: 0,
    })
    controller.attach(
      {
        getDoc: () => doc,
        getSelection: () => ({ from: caret, to: caret }),
        applyReplacement: (from, to, text) => {
          doc = doc.slice(0, from) + text + doc.slice(to)
          caret = from + text.length
        },
      },
      document.createElement('div'),
    )

    controller.open()
    await new Promise((r) => setTimeout(r, 0))
    expect(isOpen).toBe(true)
    expect(shownRows.map((r) => r.id)).toEqual(['fig:--all', 'fig:--amend'])
    expect(shownRows[0].description).toBe('Stage all modified files')

    // User accepts --all before the live shell responds.
    controller.handleKey(new KeyboardEvent('keydown', { key: 'Enter', cancelable: true }))
    expect(doc).toBe('git commit --all')

    // Late live shell response arrives after acceptance — must NOT alter the committed line.
    const lateLive: Candidate = {
      id: 'function:--amend',
      targetId: 'shell',
      providerId: 'shell',
      displayText: '--amend',
      insertText: '--amend',
      replacement: { from: 11, to: 14 },
      matchRanges: [{ from: 0, to: 3 }],
      source: 'function',
      eligibleForGhostText: true,
    }
    resolveLateLive({ candidates: [lateLive] })
    await new Promise((r) => setTimeout(r, 0))
    expect(doc).toBe('git commit --all')
    expect(isOpen).toBe(false)
  })
})
