import { describe, expect, it } from 'vitest'
import { scanSource } from './check-stop-outcome-owner.mjs'

describe('stop-outcome owner checker', () => {
  it('trips on stopRequested declarations, writes, computed accesses and destructuring', () => {
    const cases = [
      'interface BlockRecord { stopRequested: boolean }',
      'rec.stopRequested = true',
      "rec['stopRequested'] = false",
      'const rec = { stopRequested: false }',
      'const { stopRequested } = rec',
      'const stopRequested = true',
    ]
    for (const src of cases) {
      const hits = scanSource('sample.ts', src)
      expect(
        hits.some((h) => h.rule === 'stop-requested-flag'),
        src,
      ).toBe(true)
    }
  })

  it('trips on local block status writes or freezeFromAttempt inside Stop handlers', () => {
    const handlerAssign = `
      class Pane {
        signalActiveCommand(signal: string): void {
          if (signal === 'stop' && targetBlock) targetBlock.status = 'cancelled'
        }
      }
    `
    expect(scanSource('pane.ts', handlerAssign).map((h) => h.rule)).toContain(
      'local-stop-block-outcome',
    )

    const thenAssign = `
      void this.sendSessionSignal(session, signal).then(() => {
        targetBlock.status = 'interrupted'
      })
    `
    expect(scanSource('pane.ts', thenAssign).map((h) => h.rule)).toContain(
      'local-stop-block-outcome',
    )

    const thenFreeze = `
      void session.signal('stop').then(() => {
        manager.freezeFromAttempt(attempt, 0)
      })
    `
    expect(scanSource('pane.ts', thenFreeze).map((h) => h.rule)).toContain(
      'local-stop-block-outcome',
    )
  })

  it('trips when _completedStatus accepts a local flag besides the backend attempt', () => {
    const src = `
      class BlockManager {
        private _completedStatus(attempt: ExecutionAttempt, localFlag: boolean) {
          return { code: attempt.exitCode, status: localFlag ? 'cancelled' : 'failure' }
        }
      }
    `
    expect(scanSource('blocks.ts', src).map((h) => h.rule)).toContain('completed-status-local-arg')
  })

  it('fails closed on parse errors', () => {
    const hits = scanSource('broken.ts', 'export const = {')
    expect(hits.map((h) => h.rule)).toEqual(['PARSE'])
  })

  it('stays silent when block status derives solely from backend facts', () => {
    const src = `
      class BlockManager {
        startBlock() {
          const rec = { status: 'running' }
          return rec
        }
        private _completedStatus(attempt: ExecutionAttempt) {
          const code = attempt.exitCode ?? null
          const status =
            code === 0 ? 'success' : attempt.signalDelivery === 'delivered' ? 'cancelled' : 'failure'
          return { code, status }
        }
      }
      class Pane {
        private signalActiveCommand(signal: string): void {
          void this.sendSessionSignal(session, signal).then((result) => {
            if (result.outcome === 'held') showToast({ level: 'info', message: 'pending' })
          })
        }
      }
    `
    expect(scanSource('clean.ts', src)).toEqual([])
  })
})
