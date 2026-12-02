// The install row's source: a started frame makes a row, a newer progress
// moves it, and ended takes it away without leaving a finished entry
// (ADR-tyekqwf3, nocx-oalo1.8.6).
//
// The dispatcher is a fake that records the handler, so the matching here is
// the source's own and not a socket's. The last test reads main.tsx to hold the
// one wiring rule a unit test cannot otherwise see: the subscriber is
// registered before the dispatcher starts.

import { readFileSync } from 'node:fs'
import { beforeEach, describe, expect, it } from 'vitest'

import { installOperations, type OperationRowSubscriber } from './install-operations'
import { createOperationsModel } from './operations'

type Row = {
  event: 'started' | 'progress' | 'ended'
  operationId: string
  revision?: number
  kind?: 'install'
  title?: string
  machine?: string
  stage?: 'copying' | 'checking'
  done?: number
  total?: number
}

function started(over: Partial<Row> = {}): Row {
  return {
    event: 'started',
    operationId: 'attempt-1',
    revision: 1,
    kind: 'install',
    title: 'Installing the helper on this host',
    machine: 'dev@build-01',
    stage: 'copying',
    done: 0,
    total: 100,
    ...over,
  }
}

function fakeDispatcher(): {
  dispatcher: OperationRowSubscriber
  emit: (params: unknown) => void
  breakSocket: () => void
  methods: string[]
} {
  let handler: ((params: unknown) => void) | null = null
  let disconnect: (() => void) | null = null
  const methods: string[] = []
  const dispatcher: OperationRowSubscriber = {
    subscribe(method: string, fn: (params: unknown) => void): () => void {
      methods.push(method)
      handler = fn
      return () => {
        handler = null
      }
    },
    onDisconnect(fn: () => void): () => void {
      disconnect = fn
      return () => {
        disconnect = null
      }
    },
  }
  return {
    dispatcher,
    emit: (params) => handler?.(params),
    breakSocket: () => disconnect?.(),
    methods,
  }
}

let install: ReturnType<typeof installOperations> | null = null

beforeEach(() => {
  install = null
})

describe('the install row', () => {
  it('is one row with the catalogue sentence, the machine and no Cancel', () => {
    const fake = fakeDispatcher()
    install = installOperations(fake.dispatcher)
    fake.emit(started())

    const rows = install.source()
    expect(rows).toHaveLength(1)
    const row = rows[0]
    expect(row.kind).toBe('install')
    expect(row.title).toBe('Installing the helper on this host')
    expect(row.machine).toBe('dev@build-01')
    expect(row.phase).toBe('running')
    expect(row.cancel).toBeNull()
    expect(row.done).toBe(0)
    expect(row.total).toBe(100)
    expect(row.destination).toBe('')
  })

  it('reads its own method and clears on a socket break', () => {
    const fake = fakeDispatcher()
    install = installOperations(fake.dispatcher)
    expect(fake.methods).toEqual(['operation.row'])
    fake.emit(started())
    expect(install.source()).toHaveLength(1)
    fake.breakSocket()
    expect(install.source()).toHaveLength(0)
  })

  it('accepts a progress only for a live id and a newer revision', () => {
    const fake = fakeDispatcher()
    install = installOperations(fake.dispatcher)

    // No started row: a progress is nobody's.
    fake.emit({ ...started(), event: 'progress', revision: 2, done: 40 })
    expect(install.source()).toHaveLength(0)

    fake.emit(started({ revision: 3 }))
    fake.emit({ ...started(), event: 'progress', revision: 2, done: 10 })
    expect(install.source()[0].done).toBe(0)
    fake.emit({ ...started(), event: 'progress', revision: 3, done: 20 })
    expect(install.source()[0].done).toBe(0)
    fake.emit({ ...started(), event: 'progress', revision: 4, done: 30 })
    expect(install.source()[0].done).toBe(30)
  })

  it('takes the row away on ended and leaves no finished entry', () => {
    const fake = fakeDispatcher()
    install = installOperations(fake.dispatcher)
    fake.emit(started())
    const model = createOperationsModel([install.source])
    expect(model.activeCount()).toBe(1)

    fake.emit({ event: 'ended', operationId: 'attempt-1' })
    expect(install.source()).toHaveLength(0)
    expect(model.activeCount()).toBe(0)
    expect(model.operations()).toHaveLength(0)
  })

  it('draws a not-measurable stage as an absence, never as a zero bar', () => {
    const fake = fakeDispatcher()
    install = installOperations(fake.dispatcher)
    fake.emit(started({ stage: 'checking', done: 0, total: 0 }))
    expect(install.source()[0].total).toBeNull()
    expect(install.source()[0].done).toBeNull()
  })

  it('names the attempt in the row id so two attempts are two rows', () => {
    const fake = fakeDispatcher()
    install = installOperations(fake.dispatcher)
    fake.emit(started())
    fake.emit(started({ operationId: 'attempt-2' }))
    expect(install.source()).toHaveLength(2)
  })
})

describe('the composition root', () => {
  it('registers the subscriber before the dispatcher starts', () => {
    const main = readFileSync(new URL('../main.tsx', import.meta.url), 'utf8')
    const built = main.indexOf('installOperations(dispatcher)')
    const startedAt = main.lastIndexOf('dispatcher.start()')
    expect(built).toBeGreaterThan(-1)
    expect(startedAt).toBeGreaterThan(-1)
    expect(built).toBeLessThan(startedAt)
  })
})
