// What a tool call is CALLED — the one thing that tells two calls apart
// (ADR-0040), and since nocx-gqsk9 the one place a call reads as a sentence
// rather than as the wire's argument list.
//
// These assert the SENTENCE a person reads, not the shape of a data
// structure: the defect was that four announcements read as the same three
// words, and the second one was that every announcement read as a log line.

import { describe, it, expect } from 'vitest'
import { toolCallTitle } from './tool-call-title'

const SESSION = '9bb9a7602c27e8ba0741972c7049b54b'
const inThisWindow = { sessionName: (id: string) => (id === SESSION ? 'home/dev' : null) }

describe('toolCallTitle', () => {
  it('reads as an action and its target, not as the wire’s argument list', () => {
    expect(
      toolCallTitle(
        {
          tool: 'session.read',
          args: { id: 'att-04ebe92467c7e19e' },
          resource: { kind: 'session', id: SESSION },
        },
        inThisWindow,
      ),
    ).toBe('Read session · home/dev')
  })

  it('never prints an attachment or entry id, whatever key it arrives under', () => {
    const title = toolCallTitle(
      {
        tool: 'session.read',
        args: { id: 'att-04ebe92467c7e19e', actionEntryId: 'act-cf87c40a4ab68275' },
        resource: { kind: 'session', id: SESSION },
      },
      inThisWindow,
    )
    expect(title).toBe('Read session · home/dev')
    expect(title).not.toContain('att-')
    expect(title).not.toContain('act-')
  })

  it('drops an opaque value even under a key that is not named for an id', () => {
    expect(toolCallTitle({ tool: 'session.read', args: { cursor: 'a'.repeat(32) } })).toBe(
      'Read session',
    )
  })

  it('keeps a handle that is a NUMBER, because a person can act on it', () => {
    expect(toolCallTitle({ tool: 'blocks.read', args: { blockId: '3' } })).toBe(
      'blocks.read · blockId=3',
    )
  })

  it('names the pane even when no argument carried the session (nocx-i4gg7)', () => {
    expect(
      toolCallTitle(
        {
          tool: 'session.read',
          args: { start: 0, count: 24 },
          resource: { kind: 'session', id: SESSION },
        },
        inThisWindow,
      ),
    ).toBe('Read session · home/dev · lines 0–24')
  })

  it('a session-only call with no arguments still names its pane', () => {
    expect(
      toolCallTitle(
        { tool: 'session.read', args: {}, resource: { kind: 'session', id: SESSION } },
        inThisWindow,
      ),
    ).toBe('Read session · home/dev')
  })

  it('an unnameable session with no argument is the action alone, never the id', () => {
    const title = toolCallTitle(
      { tool: 'session.read', args: {}, resource: { kind: 'session', id: SESSION } },
      { sessionName: () => null },
    )
    expect(title).toBe('Read session')
    expect(title).not.toContain(SESSION)
  })

  it('a path is shown verbatim under its verb', () => {
    expect(
      toolCallTitle(
        {
          tool: 'files.read',
          args: { path: '/repo/src/main.ts' },
          resource: { kind: 'path', id: '/repo/src/main.ts' },
        },
        inThisWindow,
      ),
    ).toBe('Read file · /repo/src/main.ts')
  })

  it('a search pattern is quoted, so the words are visibly one value', () => {
    expect(toolCallTitle({ tool: 'files.search', args: { pattern: 'StepInspector' } })).toBe(
      'Search files · "StepInspector"',
    )
  })

  it('an unknown tool keeps its own name and its arguments, minus the handles', () => {
    expect(
      toolCallTitle({ tool: 'mcp.query', args: { query: 'x', cursor: 'ab'.repeat(20) } }),
    ).toBe('mcp.query · query=x')
  })

  it('an unknown session-scoped tool says which pane, by name', () => {
    const title = toolCallTitle(
      {
        tool: 'readScreen',
        args: { sessionId: SESSION },
        resource: { kind: 'session', id: SESSION },
      },
      inThisWindow,
    )
    expect(title).toBe('readScreen · home/dev')
    expect(title).not.toContain(SESSION)
  })

  it('leaves an unnameable session out rather than printing the id', () => {
    // The pane was closed, or it belongs to another window. Null is a real
    // answer, and the id is never the fallback.
    const title = toolCallTitle(
      {
        tool: 'blocks.read',
        args: { sessionId: SESSION, blockId: '7' },
        resource: { kind: 'session', id: SESSION },
      },
      { sessionName: () => null },
    )
    expect(title).toBe('blocks.read · blockId=7')
    expect(title).not.toContain(SESSION)
  })

  it('a call with no arguments is its action — or its tool name when unknown', () => {
    expect(toolCallTitle({ tool: 'git.status' })).toBe('Git status')
    expect(toolCallTitle({ tool: 'git.status', args: {} })).toBe('Git status')
    expect(toolCallTitle({ tool: 'mcp.status' })).toBe('mcp.status')
  })

  it('tells two calls of one tool apart by what they asked for', () => {
    const read = (blockId: string) =>
      toolCallTitle(
        {
          tool: 'blocks.read',
          args: { sessionId: SESSION, blockId },
          resource: { kind: 'session', id: SESSION },
        },
        inThisWindow,
      )
    expect(read('3')).toBe('blocks.read · home/dev · blockId=3')
    expect(read('4')).toBe('blocks.read · home/dev · blockId=4')
    expect(read('3')).not.toBe(read('4'))
  })

  it('keeps the order the model spelled its arguments in', () => {
    expect(
      toolCallTitle({ tool: 'blocks.read', args: { start: 0, count: 20, blockId: 'b' } }),
    ).toBe('blocks.read · start=0 · count=20 · blockId=b')
  })

  it('a value that is not a string is its compact JSON — what the model sent', () => {
    expect(
      toolCallTitle({ tool: 'run', args: { command: 'ls -la', timeoutMs: 5000, quiet: true } }),
    ).toBe('run · command="ls -la" · timeoutMs=5000 · quiet=true')
    expect(toolCallTitle({ tool: 'files.write', args: { lines: ['a', 'b'] } })).toBe(
      'files.write · lines=["a","b"]',
    )
  })

  it('quotes a session name that carries a space, so the pairs stay readable', () => {
    // A value with a space in it stops being one value when the parts are
    // joined: tab titles are written by people and are the common case
    // (nocx-hp8p2.12).
    expect(
      toolCallTitle(
        {
          tool: 'session.read',
          args: { id: 'att-cf87c40a4ab68275' },
          resource: { kind: 'session', id: 'sess-1' },
        },
        { sessionName: () => '* Claude Code' },
      ),
    ).toBe('Read session · "* Claude Code"')
  })

  it('nothing a person could need is truncated: the title is what the ⋮ copies', () => {
    const long = '/repo/' + 'very-long-directory-name/'.repeat(20) + 'file.ts'
    expect(toolCallTitle({ tool: 'files.read', args: { path: long } })).toBe(`Read file · ${long}`)
  })

  it('an argument with no readable value is left out rather than shown empty', () => {
    expect(toolCallTitle({ tool: 'files.read', args: { path: '/a', cursor: null } })).toBe(
      'Read file · /a',
    )
  })
})
