// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'

import { blockReceipt } from './block-receipt'

/** A command block as blocks.ts builds it: the header carries the location
 *  and the command, and the body holds whatever the command printed. */
function block(command: string, location = ''): HTMLElement {
  const el = document.createElement('div')
  el.className = 'cmd-block'
  const header = document.createElement('div')
  header.className = 'cmd-header'
  header.dataset.location = location
  const text = document.createElement('span')
  text.className = 'cmd-header-text'
  text.textContent = command
  header.append(text)
  el.append(header)
  return el
}

describe('blockReceipt — what a transition block says instead of "no output"', () => {
  it('an interactive ssh login is the destination it named', () => {
    expect(blockReceipt(block('ssh dev@staging'))).toBe('Connected to dev@staging')
    expect(blockReceipt(block('ssh -p 2222 web-01'))).toBe('Connected to web-01')
  })

  it.each(['failure', 'cancelled'])('a transition with outcome %s earns no receipt', (outcome) => {
    const login = block('ssh -q badhost')
    login.dataset.outcome = outcome
    expect(blockReceipt(login)).toBeNull()

    const logout = block('exit', 'dev@staging')
    logout.dataset.outcome = outcome
    expect(blockReceipt(logout)).toBeNull()
  })

  it('an ordinary command earns no receipt — it really printed nothing', () => {
    expect(blockReceipt(block('true'))).toBeNull()
    expect(blockReceipt(block('mkdir -p /tmp/x'))).toBeNull()
  })

  it('an ssh the parser refuses earns no receipt — a guess is worse than silence', () => {
    // A remote command, a pipeline, an unknown option: ssh-transition refuses
    // all three because it cannot say where the person went.
    expect(blockReceipt(block('ssh host uptime'))).toBeNull()
    expect(blockReceipt(block('ssh host | tee log'))).toBeNull()
    expect(blockReceipt(block('ssh -Z host'))).toBeNull()
  })

  it('exit inside a remote shell names the host that was left', () => {
    expect(blockReceipt(block('exit', 'dev@staging'))).toBe('Disconnected from dev@staging')
  })

  it('exit on this machine is not a transition — the pane goes, not the connection', () => {
    expect(blockReceipt(block('exit'))).toBeNull()
  })

  it('the recorded command wins over the masked header text', () => {
    const el = block('ssh {{secret:staging}}')
    el.setAttribute('data-recorded-command', 'ssh dev@staging')
    expect(blockReceipt(el)).toBe('Connected to dev@staging')
  })
})
