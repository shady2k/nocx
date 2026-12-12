// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { panelDownloadTicket } from './panel-download'

describe('the Files iframe download message', () => {
  it('accepts only its current frame, exact origin and a ticket without extra data', () => {
    const frame = document.createElement('iframe')
    const other = document.createElement('iframe')
    document.body.append(frame, other)
    try {
      const origin = 'http://127.0.0.1:45121'
      const data = { type: 'davish.panel.save-download', ticket: 'a'.repeat(64) }
      const check = (overrides: MessageEventInit) =>
        panelDownloadTicket(
          new MessageEvent('message', { source: frame.contentWindow, origin, data, ...overrides }),
          frame,
          origin,
        )
      expect(check({})).toEqual(data.ticket)
      expect(check({ source: other.contentWindow })).toBeUndefined()
      expect(check({ origin: 'http://127.0.0.1:45122' })).toBeUndefined()
      expect(check({ data: { ...data, path: '/chosen-by-frame' } })).toBeUndefined()
      expect(check({ data: { ...data, ticket: 'bad' } })).toBeUndefined()
    } finally {
      frame.remove()
      other.remove()
    }
  })
})
