import { describe, expect, it } from 'vitest'
import { serverPanelKey } from './server-panel'

describe('server panel identity', () => {
  it('deduplicates a module only within the same server session', () => {
    expect(serverPanelKey('session-1', 'services')).toBe(serverPanelKey('session-1', 'services'))
    expect(serverPanelKey('session-1', 'services')).not.toBe(
      serverPanelKey('session-2', 'services'),
    )
    expect(serverPanelKey('session-1', 'services')).not.toBe(serverPanelKey('session-1', 'logs'))
  })
})
