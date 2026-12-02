// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { applyTerminalFont } from './terminal-font'
import { showToast } from './ui/toast'

vi.mock('./log', () => ({ log: { warn: vi.fn() } }))
vi.mock('./ui/toast', () => ({ showToast: vi.fn() }))

afterEach(() => {
  vi.clearAllMocks()
})

describe('terminal font selection', () => {
  it('applies a loaded bundled font and restores the theme default on reset', async () => {
    const root = document.createElement('div')
    Object.defineProperty(document, 'fonts', {
      configurable: true,
      value: { load: vi.fn().mockResolvedValue([{}]) },
    })
    await applyTerminalFont('nordwand-mono', root)
    expect(root.dataset.terminalFont).toBe('nordwand-mono')
    await applyTerminalFont('system', root)
    expect(root.dataset.terminalFont).toBeUndefined()
  })

  it('loads the shared symbols and all four OpenMono faces before applying the choice', async () => {
    const root = document.createElement('div')
    const load = vi.fn().mockResolvedValue([{}])
    Object.defineProperty(document, 'fonts', { configurable: true, value: { load } })

    await applyTerminalFont('openmono', root)

    expect(load.mock.calls).toEqual([
      ['400 14px "Nerd Symbols Mono"', '\ue0b0'],
      ['400 14px "OpenMono"'],
      ['italic 400 14px "OpenMono"'],
      ['700 14px "OpenMono"'],
      ['italic 700 14px "OpenMono"'],
    ])
    expect(root.dataset.terminalFont).toBe('openmono')
  })

  it('keeps Nordwand Mono when an OpenMono face is missing', async () => {
    const root = document.createElement('div')
    root.dataset.terminalFont = 'nordwand-mono'
    const load = vi.fn((face: string) =>
      Promise.resolve(face === 'italic 700 14px "OpenMono"' ? [] : [{}]),
    )
    Object.defineProperty(document, 'fonts', { configurable: true, value: { load } })

    await applyTerminalFont('openmono', root)

    expect(root.dataset.terminalFont).toBe('nordwand-mono')
    expect(showToast).toHaveBeenCalledWith({
      level: 'danger',
      message: 'Could not load OpenMono. The terminal is still using its previous font.',
    })
  })

  it('keeps the latest selection when a bundled face finishes loading late', async () => {
    let finish!: () => void
    const loading = new Promise<void>((resolve) => {
      finish = resolve
    })
    const root = document.createElement('div')
    const load = vi.fn(async (font: string) => {
      if (font.includes('Nordwand Mono')) await loading
      return [{}]
    })
    Object.defineProperty(document, 'fonts', { configurable: true, value: { load } })
    const pending = applyTerminalFont('nordwand-mono', root)
    await vi.waitFor(() => expect(load).toHaveBeenCalledWith('400 14px "Nordwand Mono"'))
    await applyTerminalFont('openmono', root)
    finish()
    await pending
    expect(root.dataset.terminalFont).toBe('openmono')
  })

  it('loads the chain’s private-use face even when the theme stack is chosen', async () => {
    // nocx-peg8e.1.3: the browser draws a private-use codepoint from the
    // primary font's .notdef — exactly one cell — until the symbols face
    // arrives, and the swap moves every column after it. A face fetched
    // before the first pane never swaps. The theme stack is the default, so
    // this is the branch that used to touch no font at all.
    const root = document.createElement('div')
    const load = vi.fn().mockResolvedValue([{}])
    Object.defineProperty(document, 'fonts', { configurable: true, value: { load } })
    await applyTerminalFont('system', root)
    expect(load).toHaveBeenCalledWith('400 14px "Nerd Symbols Mono"', '\ue0b0')
  })

  it('leaves the current font in place and reports a bundled font load failure', async () => {
    const root = document.createElement('div')
    Object.defineProperty(document, 'fonts', {
      configurable: true,
      value: { load: vi.fn().mockRejectedValue(new Error('font unavailable')) },
    })
    await applyTerminalFont('nordwand-mono', root)
    expect(root.dataset.terminalFont).toBeUndefined()
    expect(showToast).toHaveBeenCalledWith(expect.objectContaining({ level: 'danger' }))
  })
})
