// @vitest-environment jsdom
// The pet over a pane (nocx-q4qeh.1).
//
// This is the check that a PERSON gets a pet, not that the modules compose:
// blocks exist, the layer appears over them, the animal stands on a block's
// top edge, and finishing a command visibly changes what it is doing. jsdom
// computes no layout, so the rectangles are stated — the arithmetic they feed
// is what is under test, and the pixels are confirmed in the browser.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createComponent } from 'solid-js'
import { render } from 'solid-js/web'
import { PetOverlay, timingFrom, DEFAULT_LEDGES } from './overlay'
import { loadPack, type ImageSource, type PetPack } from './pack'
import { DEFAULT_TUNING, type PetTuning } from './pet'
import { CommandEditor } from '../editor'
import { StatusCard } from '../ui/status-card'

const CELL = 10

const PACK: PetPack = {
  id: 'test',
  cell: CELL,
  fps: 10,
  clips: {
    idle: { mode: 'loop', pause: 0, takes: [{ file: 'idle.png', frames: 2 }] },
    walk: { mode: 'loop', takes: [{ file: 'walk.png', frames: 2 }] },
    run: { mode: 'loop', takes: [{ file: 'run.png', frames: 2 }] },
    meow: { mode: 'once', takes: [{ file: 'meow.png', frames: 2 }] },
    itch: { mode: 'once', takes: [{ file: 'itch.png', frames: 2 }] },
    licking: { mode: 'loop', takes: [{ file: 'licking.png', frames: 2 }] },
    laying: { mode: 'transition', takes: [{ file: 'laying.png', frames: 4 }] },
    sitting: { mode: 'once', takes: [{ file: 'sitting.png', frames: 1 }] },
  },
  locomotion: { idle: 'idle', walk: 'walk', run: 'run', fall: 'run' },
  activity: {
    sit: 'sitting',
    groom: 'idle',
    stretch: 'idle',
    lie: 'laying',
    scratch: 'itch',
    meow: 'meow',
    sleep: 'idle',
  },
  strideBodies: { walk: 1, run: 3 },
}

const AIR_PACK: PetPack = {
  ...PACK,
  airFrames: { rise: 1, apex: 0, fall: 1 },
}

const PAUSE_PACK: PetPack = {
  ...PACK,
  clips: {
    ...PACK.clips,
    idle: { ...PACK.clips.idle, pause: [0.4, 2.0] },
  },
}

const RETURN_PACK: PetPack = {
  ...PACK,
  activity: { ...PACK.activity, stretch: 'meow' },
}
const GROOM_PACK: PetPack = {
  ...PACK,
  clips: {
    ...PACK.clips,
    licking: {
      mode: 'loop',
      takes: [
        { file: 'licking1.png', frames: 2 },
        { file: 'licking2.png', frames: 2 },
      ],
    },
  },
  activity: { ...PACK.activity, stretch: 'licking' },
}

/** Every clip paints a 4×4 animal at (3,5) of a 10×10 cell. */
const IMAGES: ImageSource = {
  load(url) {
    const frames = url.endsWith('sitting.png') ? 1 : url.endsWith('laying.png') ? 4 : 2
    const width = CELL * frames
    const alpha = new Uint8ClampedArray(width * CELL)
    for (let f = 0; f < frames; f++) {
      for (let y = 5; y < 9; y++)
        for (let x = 3; x < 7; x++) alpha[y * width + (f * CELL + x)] = 255
    }
    return Promise.resolve({ width, height: CELL, alpha })
  },
}

function rect(left: number, top: number, right: number, bottom: number): DOMRect {
  return {
    left,
    top,
    right,
    bottom,
    width: right - left,
    height: bottom - top,
    x: left,
    y: top,
    toJSON: () => ({}),
  }
}

interface Stand {
  host: HTMLElement
  blocks: HTMLElement
  frames: ((t: number) => void)[]
  pump(seconds: number): void
}

function addBlock(s: Stand, top: number): HTMLElement {
  const b = document.createElement('div')
  b.className = 'cmd-block'
  b.getBoundingClientRect = () => rect(50, top, 550, top + 40)
  s.blocks.appendChild(b)
  return b
}
function pointerMove(s: Stand, x: number, y: number, buttons = 0): void {
  const event = new Event('pointermove')
  Object.defineProperties(event, {
    clientX: { value: x },
    clientY: { value: y },
    buttons: { value: buttons },
  })
  s.host.dispatchEvent(event)
}

function stand(blockTops: number[]): Stand {
  const host = document.createElement('div')
  const blocks = document.createElement('div')
  // The real terrain is taken from the ACTIVE pane, so the stand wears the
  // class the selector names rather than the test naming its own — otherwise
  // the default ground would go untested and only a browser would notice.
  blocks.className = 'pane active'
  host.appendChild(blocks)
  document.body.appendChild(host)
  host.getBoundingClientRect = () => rect(0, 0, 600, 400)
  for (const top of blockTops) {
    const b = document.createElement('div')
    b.className = 'cmd-block'
    b.getBoundingClientRect = () => rect(50, top, 550, top + 40)
    blocks.appendChild(b)
  }
  const frames: ((t: number) => void)[] = []
  let t = 0
  return {
    host,
    blocks,
    frames,
    pump(seconds: number) {
      const steps = Math.round(seconds * 60)
      for (let i = 0; i < steps; i++) {
        const cb = frames.pop()
        if (!cb) return
        t += 1000 / 60
        cb(t)
      }
    },
  }
}

/** A settings stub the test can flip. */
function settingsStub(enabled = true, height = 34, base = '/p/') {
  const listeners = new Set<() => void>()
  return {
    enabled: () => enabled,
    height: () => height,
    base: () => base,
    onChange: (cb: () => void) => {
      listeners.add(cb)
      return () => listeners.delete(cb)
    },
    set(next: { enabled?: boolean; height?: number; base?: string }) {
      if (next.enabled !== undefined) enabled = next.enabled
      if (next.height !== undefined) height = next.height
      if (next.base !== undefined) base = next.base
      for (const l of [...listeners]) l()
    },
  }
}

function overlayOn(
  s: Stand,
  rng = () => 0.99,
  settings: ReturnType<typeof settingsStub> = settingsStub(),
  pack: PetPack = PACK,
  tuning?: PetTuning,
): PetOverlay {
  return new PetOverlay({
    settings,
    host: s.host,
    blocks: s.blocks,
    pack,
    imageSource: IMAGES,
    tuning,
    rng,
    raf: (cb) => {
      s.frames.push(cb)
      return s.frames.length
    },
    caf: () => {},
  })
}

describe('a pet over a pane', () => {
  it('ignores churn inside a hidden pane but measures it when shown', async () => {
    const s = stand([200])
    const other = document.createElement('div')
    other.className = 'pane'
    const block = document.createElement('div')
    block.className = 'cmd-block'
    block.getBoundingClientRect = () => rect(50, 150, 550, 190)
    const text = document.createTextNode('2.0s')
    block.append(text)
    other.append(block)
    s.host.append(other)
    const measure = vi.spyOn(s.host, 'getBoundingClientRect')
    const overlay = overlayOn({ ...s, blocks: s.host })
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      s.pump(1)
      measure.mockClear()
      // Both in-place Text edits (characterData, as in streaming answer lines
      // and Meta duration ticks) and childList churn in a background pane must
      // not trigger a terrain sweep.
      text.appendData(' -> 2.1s')
      block.append(document.createElement('span'))
      await Promise.resolve()
      s.pump(0.3)
      expect(measure).not.toHaveBeenCalled()
      s.blocks.classList.remove('active')
      other.classList.add('active')
      await Promise.resolve()
      s.pump(0.3)
      expect(block.dataset.petLedge).toBeDefined()
      measure.mockClear()
      // Once the pane is visible, editing the same Text node in place must
      // invalidate terrain without any scroll or childList change.
      text.appendData(' -> 3.0s')
      await Promise.resolve()
      s.pump(0.3)
      expect(measure).toHaveBeenCalled()
    } finally {
      overlay.dispose()
    }
  })

  it('still measures mutations in shared chrome outside any pane and when custom ledges are configured', async () => {
    const s = stand([200])
    const chrome = document.createElement('div')
    chrome.className = 'chrome-bar'
    s.host.append(chrome)
    const measure = vi.spyOn(s.host, 'getBoundingClientRect')
    const overlay = overlayOn({ ...s, blocks: s.host })
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      s.pump(1)
      measure.mockClear()
      chrome.textContent = 'updated'
      await Promise.resolve()
      s.pump(0.3)
      expect(measure).toHaveBeenCalled()
    } finally {
      overlay.dispose()
    }

    const s2 = stand([200])
    const hidden = document.createElement('div')
    hidden.className = 'pane'
    const inner = document.createElement('div')
    inner.className = 'cmd-block'
    inner.getBoundingClientRect = () => rect(50, 150, 550, 190)
    hidden.append(inner)
    s2.host.append(hidden)
    const measureCustom = vi.spyOn(s2.host, 'getBoundingClientRect')
    const overlayCustom = new PetOverlay({
      settings: settingsStub(),
      host: s2.host,
      blocks: s2.host,
      ledges: [{ selector: '.pane .cmd-block', edge: 'top' }],
      pack: PACK,
      imageSource: IMAGES,
      rng: () => 0.99,
      raf: (cb) => {
        s2.frames.push(cb)
        return s2.frames.length
      },
      caf: () => {},
    })
    try {
      await vi.waitFor(() => expect(s2.frames.length).toBeGreaterThan(0))
      s2.pump(1)
      measureCustom.mockClear()
      inner.textContent = 'changed'
      await Promise.resolve()
      s2.pump(0.3)
      expect(measureCustom).toHaveBeenCalled()
    } finally {
      overlayCustom.dispose()
    }
  })

  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('does not publish the same pet state again on the next animation frame', async () => {
    const s = stand([200])
    const overlay = overlayOn(s)
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      s.pump(1)
      const layer = s.host.querySelector('.pet-layer')!
      expect(layer.getAttribute('data-doing')).toBeTruthy()
      const observer = new MutationObserver(() => {})
      observer.observe(layer, { attributes: true, attributeOldValue: true })
      s.pump(1 / 60)
      const records = observer.takeRecords()
      observer.disconnect()
      for (const change of records) {
        if (change.attributeName?.startsWith('data-'))
          expect(layer.getAttribute(change.attributeName)).not.toBe(change.oldValue)
      }
    } finally {
      overlay.dispose()
    }
  })

  it('runs clear of a focused terminal insertion but not a navigation key', async () => {
    const s = stand([200])
    const overlay = overlayOn(s)
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      s.pump(3)
      const input = document.createElement('textarea')
      input.className = 'ui-terminal-input'
      input.getBoundingClientRect = () => rect(300, 180, 301, 195)
      s.host.append(input)
      input.focus()
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }))
      s.pump(1 / 60)
      expect(overlay.playing).not.toBe('run')
      vi.spyOn(performance, 'now').mockReturnValue(3017)
      input.dispatchEvent(new InputEvent('input', { inputType: 'insertText', bubbles: true }))
      s.pump(1 / 60)
      expect(overlay.playing).toBe('run')
      expect(document.activeElement).toBe(input)
    } finally {
      vi.restoreAllMocks()
      overlay.dispose()
    }
  })

  it('reads selection once per frame, not from each passive pointer event', async () => {
    const s = stand([200])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    const getSelection = vi.spyOn(window, 'getSelection').mockReturnValue(null)
    pointerMove(s, 300, 183)
    pointerMove(s, 304, 183)
    expect(getSelection).not.toHaveBeenCalled()
    s.pump(1 / 60)
    expect(getSelection).toHaveBeenCalledTimes(1)
    getSelection.mockRestore()
  })

  it('puts a layer over the pane and nothing inside the blocks', async () => {
    const s = stand([200])
    overlayOn(s)
    await vi.waitFor(() => expect(s.host.querySelector('.pet-layer')).not.toBeNull())
    expect(s.blocks.querySelector('.pet-layer')).toBeNull()
    expect(s.blocks.querySelectorAll('.cmd-block')).toHaveLength(1)
  })

  it('separates world placement from expressive transform and reports phase', async () => {
    const s = stand([200])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)

    const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    const sprite = s.host.querySelector<HTMLElement>('.pet-sprite')!
    expect(layer.dataset.phase).toBe('none')
    expect(world.parentElement).toBe(layer)
    expect(sprite.parentElement).toBe(world)
    expect(world.style.transform).toMatch(/^translate\(.*\) scaleX\([-\d]+\)$/)
    expect(sprite.style.transform).toBe('rotate(0deg) scale(1, 1)')
  })

  it('falls in and comes to rest ON a command block', async () => {
    const s = stand([200])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    // 4 painted rows of a 10px cell scaled to 34px tall → the transform's y
    // puts the animal's feet on the block's top edge.
    const m = /translate\(([-\d.]+)px, ([-\d.]+)px\)/.exec(world.style.transform)
    expect(m).not.toBeNull()
    expect(Number(m![2]) + 34).toBeCloseTo(200, 0)
  })

  it('drops when the block carrying the pet leaves the pane', async () => {
    const s = stand([200])
    const block = s.blocks.querySelector<HTMLElement>('.cmd-block')!
    let top = 200
    block.getBoundingClientRect = () => rect(50, top, 550, top + 40)
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    s.host.dispatchEvent(new Event('scroll'))
    s.pump(1 / 60)

    const beforeWorld = s.host.querySelector<HTMLElement>('.pet-world')!
    const before =
      Number(/translate\(([-\d.]+)px, ([-\d.]+)px\)/.exec(beforeWorld.style.transform)![2]) + 34
    expect(before).toBeCloseTo(200, 0)

    top = 1000
    s.pump(0.5)
    const afterWorld = s.host.querySelector<HTMLElement>('.pet-world')!
    const after =
      Number(/translate\(([-\d.]+)px, ([-\d.]+)px\)/.exec(afterWorld.style.transform)![2]) + 34
    expect(after).toBeGreaterThan(before)
    expect(after).toBeLessThan(s.host.getBoundingClientRect().height)
  })
  it('keeps an edge block inside the pane from the first painted frame', async () => {
    const s = stand([200])
    const block = s.blocks.querySelector<HTMLElement>('.cmd-block')!
    block.getBoundingClientRect = () => rect(0, 200, 600, 240)
    overlayOn(s, () => 0.99, settingsStub(true, 96))
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))

    for (let frame = 0; frame < 60; frame++) {
      pointerMove(s, 310, 183)
      s.pump(1 / 60)
    }
    pointerMove(s, 260, 183)
    for (let frame = 0; frame < 300; frame++) {
      s.pump(1 / 60)
      const world = s.host.querySelector<HTMLElement>('.pet-world')!
      const match = /translate\(([-\d.]+)px,/.exec(world.style.transform)
      expect(match).not.toBeNull()
      const left = Number(match![1])
      const width = Number.parseFloat(world.style.width)
      expect(left).toBeGreaterThanOrEqual(0)
      expect(left + width).toBeLessThanOrEqual(s.host.getBoundingClientRect().width)
    }
  })
  it('keeps the visible animal inside the pane at maximum size', async () => {
    const s = stand([])
    overlayOn(s, () => 0.99, settingsStub(true, 96))
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))

    for (let frame = 0; frame < 180; frame++) {
      s.pump(1 / 60)
      const world = s.host.querySelector<HTMLElement>('.pet-world')!
      const match = /translate\(([-\d.]+)px, ([-\d.]+)px\)/.exec(world.style.transform)
      expect(match).not.toBeNull()
      const left = Number(match![1])
      const width = Number.parseFloat(world.style.width)
      expect(left).toBeGreaterThanOrEqual(0)
      expect(left + width).toBeLessThanOrEqual(s.host.getBoundingClientRect().width)
    }
  })

  it('keeps a hard-edged contact shadow on ground, not on the window floor', async () => {
    const s = stand([200])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(1 / 60)
    const shadow = s.host.querySelector<HTMLElement>('.pet-shadow')!
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    expect(shadow.parentElement).toBe(world)
    expect(shadow.hidden).toBe(true)

    s.pump(3)
    expect(shadow.hidden).toBe(false)
    expect(shadow.style.width).toBe('36%')

    const floor = stand([])
    overlayOn(floor)
    await vi.waitFor(() => expect(floor.frames.length).toBeGreaterThan(0))
    floor.pump(3)
    expect(floor.host.querySelector<HTMLElement>('.pet-shadow')!.hidden).toBe(true)
  })

  it('widens the shadow during the final 200ms before landing', async () => {
    const s = stand([200])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    const shadow = s.host.querySelector<HTMLElement>('.pet-shadow')!
    const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
    let sawPreContact = false
    let firstWidth = 0
    for (let i = 0; i < 60; i++) {
      s.pump(1 / 60)
      if (!shadow.hidden) {
        sawPreContact = true
        expect(layer.dataset.phase).toBe('none')
        firstWidth = Number.parseFloat(shadow.style.width)
        expect(firstWidth).toBeGreaterThanOrEqual(36)
        expect(firstWidth).toBeLessThan(42)
        break
      }
    }
    expect(sawPreContact).toBe(true)

    s.pump(0.05)
    const nearWidth = Number.parseFloat(shadow.style.width)
    expect(nearWidth).toBeGreaterThan(firstWidth)
    expect(nearWidth).toBeLessThanOrEqual(42)

    s.pump(0.4)
    expect(shadow.hidden).toBe(false)
    expect(shadow.style.width).toBe('36%')
  })

  it('reacts once to a hundred keystrokes in one return session', async () => {
    const s = stand([200])
    const pet = overlayOn(s, () => 0.5, settingsStub(), RETURN_PACK)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(5 * 60 + 1)
    pet.onUserActivity()
    s.pump(0.05)
    const firstFrame = s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundPosition
    for (let i = 1; i < 100; i++) pet.onUserActivity()
    s.pump(0.05)
    expect(pet.playing).toBe('meow')
    expect(s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundPosition).not.toBe(
      firstFrame,
    )
  })

  it('does not treat focus changes as human activity', async () => {
    const s = stand([200])
    const pet = overlayOn(s, () => 0.5, settingsStub(), RETURN_PACK)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(5 * 60 + 1)
    s.host.dispatchEvent(new FocusEvent('focus'))
    s.host.dispatchEvent(new FocusEvent('blur'))
    s.pump(1 / 60)
    expect(pet.playing).not.toBe('meow')
  })
  it('holds one airborne frame and tilts with downward speed', async () => {
    const s = stand([200])
    overlayOn(s, () => 0.99, settingsStub(), AIR_PACK)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(1 / 60)
    const sprite = s.host.querySelector<HTMLElement>('.pet-sprite')!
    const first = sprite.style.backgroundPosition
    expect(first).toContain('px')
    expect(sprite.style.transform).toMatch(/^rotate\([0-9.]+deg\) scale\(1, 1\)$/)
    s.pump(0.1)
    expect(sprite.style.backgroundPosition).toBe(first)
  })

  it('keeps the one-frame fallback for packs without airborne poses', async () => {
    const s = stand([200])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(1 / 60)
    const sprite = s.host.querySelector<HTMLElement>('.pet-sprite')!
    const first = sprite.style.backgroundPosition
    s.pump(0.2)
    expect(sprite.style.backgroundPosition).toBe(first)
  })

  it('carries a pause range into drawing timing', () => {
    expect(timingFrom(PAUSE_PACK).locomotion.idle.pause).toEqual([0.4, 2.0])
  })

  it('resolves one pause per loop cycle without growing the accumulator', async () => {
    const draws = vi.fn(() => 0)
    const s = stand([200])
    const pet = overlayOn(s, draws, settingsStub(), PAUSE_PACK)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    pet.attendTo('shell')
    const before = draws.mock.calls.length
    s.pump(30)
    expect(draws.mock.calls.length - before).toBeLessThan(200)
  })
  it('drops when the block under it is removed, rather than jumping to another', async () => {
    const s = stand([150, 300])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    const yOf = () => Number(/translate\([-\d.]+px, ([-\d.]+)px\)/.exec(world.style.transform)![1])
    const landed = yOf()
    s.blocks.querySelector('.cmd-block')!.remove()
    // Let the mutation observer deliver — the overlay learns the layout moved
    // from an observer, never by re-measuring inside the frame.
    await new Promise((r) => setTimeout(r, 0))
    // A tenth of a second of falling: far enough to see it move, nowhere near
    // the next block. The assertion IS the no-teleport rule.
    s.pump(0.1)
    expect(yOf()).toBeGreaterThan(landed)
    expect(yOf()).toBeLessThan(300)
  })

  it('a finished command changes what the pet is doing', async () => {
    const s = stand([200])
    const pet = overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    pet.reactTo('success')
    s.pump(1 / 60)
    expect(pet.playing).toBe('meow')
    pet.reactTo('failure')
    s.pump(1 / 60)
    expect(pet.playing).toBe('itch')
  })

  it('leaves the answer on the layer after the drawing has finished', async () => {
    // What the e2e suite reads. `data-doing` carries the blink and a poll can
    // miss it between two samples; `data-answer` is the answer itself, and it
    // is still there when the cat has gone back to grooming.
    const s = stand([200])
    const pet = overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
    expect(layer.dataset.answer).toBe('none')
    pet.reactTo('success')
    s.pump(1 / 60)
    expect(layer.dataset.answer).toBe('meow')
    s.pump(3)
    expect(layer.dataset.doing).not.toContain('meow')
    expect(layer.dataset.answer).toBe('meow')
    pet.reactTo('failure')
    s.pump(1 / 60)
    expect(layer.dataset.answer).toBe('scratch')
  })

  it('keeps a once clip through its final frame before changing activity', async () => {
    const s = stand([200])
    const pet = overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    pet.reactTo('success')
    pet.attendTo('shell')
    s.pump(0.15)
    expect(pet.playing).toBe('meow')
    s.pump(0.1)
    expect(pet.playing).not.toBe('meow')
  })

  it('repeats a loop occupation after its drawing cycle closes', async () => {
    const s = stand([200])
    const pet = overlayOn(s, () => 0.5, settingsStub(), GROOM_PACK)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(5 * 60 + 1)
    pet.onUserActivity()
    s.pump(1 / 60)
    const firstCycleFrame =
      s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundPosition
    expect(pet.playing).toBe('licking')
    s.pump(0.21)
    expect(pet.playing).toBe('licking')
    expect(s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundPosition).toBe(
      firstCycleFrame,
    )
  })

  it('plays transition frames forward, rests, then backward', async () => {
    const s = stand([200])
    const tuning = { ...DEFAULT_TUNING, reactionHold: 0.05 }
    const pet = overlayOn(s, () => 0.5, settingsStub(), PACK, tuning)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    pet.reactTo('failure', 'agent')
    s.pump(1 / 60)
    const frameOf = () =>
      -Number(
        /^(-[\d.]+)px/.exec(
          s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundPosition,
        )![1],
      ) / 8.5
    s.pump(0.3)
    expect(pet.playing).toBe('laying')
    expect(frameOf()).toBe(33)
    s.pump(0.1)
    expect(pet.playing).toBe('laying')
    expect(frameOf()).toBe(33)
    s.pump(0.2)
    expect(pet.playing).toBe('laying')
    expect(frameOf()).toBe(23)
    s.pump(0.5)
    expect(pet.playing).not.toBe('laying')
  })
  it('chooses a fresh loop take at every drawing boundary', async () => {
    const s = stand([200])
    const rng = vi.fn(() => 0)
    const pet = overlayOn(s, rng, settingsStub(), GROOM_PACK)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    pet.reactTo('success', 'agent')
    s.pump(1 / 60)
    const firstTake = s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundImage
    rng.mockReturnValue(0.99)
    s.pump(0.2)
    expect(pet.playing).toBe('licking')
    expect(s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundImage).not.toBe(
      firstTake,
    )
  })

  it('restarts a repeated reaction even when it uses the same clip', async () => {
    const s = stand([200])
    const pet = overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    pet.reactTo('success')
    s.pump(0.19)
    const lateFrame = s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundPosition
    pet.reactTo('success')
    s.pump(0.05)
    const restarted = s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundPosition
    expect(restarted).not.toBe(lateFrame)
  })

  it('derives pixel strides from the loaded trim and body-length factors', async () => {
    const loaded = await loadPack(PACK, '/', IMAGES)
    const timing = timingFrom(PACK, loaded)
    expect(loaded.trim).toEqual({ x0: 3, y0: 5, x1: 7, y1: 9 })
    expect(timing.strides).toEqual({ walk: 4, run: 12 })
    expect(timing.strides.run / timing.strides.walk).toBe(3)
  })

  it('leaves the terminal untouched when the pack will not load', async () => {
    const s = stand([200])
    new PetOverlay({
      host: s.host,
      blocks: s.blocks,
      pack: PACK,
      settings: settingsStub(),
      imageSource: { load: () => Promise.reject(new Error('gone')) },
      raf: (cb) => {
        s.frames.push(cb)
        return s.frames.length
      },
      caf: () => {},
    })
    await vi.waitFor(() => expect(s.host.querySelector('.pet-layer')).toBeNull())
    expect(s.blocks.querySelectorAll('.cmd-block')).toHaveLength(1)
  })

  it('takes its layer with it when disposed', async () => {
    const s = stand([200])
    const pet = overlayOn(s)
    await vi.waitFor(() => expect(s.host.querySelector('.pet-layer')).not.toBeNull())
    pet.dispose()
    expect(s.host.querySelector('.pet-layer')).toBeNull()
  })
})

describe('the setting governs it', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('fetches nothing at all while pets are off', async () => {
    const s = stand([200])
    const load = vi.fn((url: string) => IMAGES.load(url))
    new PetOverlay({
      host: s.host,
      blocks: s.blocks,
      pack: PACK,
      imageSource: { load },
      settings: settingsStub(false),
      raf: (cb) => {
        s.frames.push(cb)
        return s.frames.length
      },
      caf: () => {},
    })
    await new Promise((r) => setTimeout(r, 0))
    // A decoration somebody declined must cost them no bytes.
    expect(load).not.toHaveBeenCalled()
    expect(s.host.querySelector('.pet-layer')).toBeNull()
  })

  it('arrives when the setting is switched on, and leaves when switched off', async () => {
    const s = stand([200])
    const set = settingsStub(false)
    overlayOn(s, () => 0.99, set)
    expect(s.host.querySelector('.pet-layer')).toBeNull()

    set.set({ enabled: true })
    await vi.waitFor(() => expect(s.host.querySelector('.pet-layer')).not.toBeNull())

    set.set({ enabled: false })
    expect(s.host.querySelector('.pet-layer')).toBeNull()
  })

  it('redraws at the new size, and re-measures the ground against it', async () => {
    // A ledge 40px from the top is ground for a 34px cat and a ceiling for a
    // 60px one. Changing the size must re-derive the terrain, not just scale
    // the sprite.
    const s = stand([40, 300])
    const set = settingsStub(true, 34)
    overlayOn(s, () => 0.99, set)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    expect(world.style.height).toBe('34px')
    const yOf = () => Number(/translate\([-\d.]+px, ([-\d.]+)px\)/.exec(world.style.transform)![1])
    expect(yOf() + 34).toBeCloseTo(40, 0)

    set.set({ height: 60 })
    s.pump(3)
    expect(world.style.height).toBe('60px')
    // The 40px ledge no longer clears a 60px cat, so it fell to the next one.
    expect(yOf() + 60).toBeCloseTo(300, 0)
  })
})

describe('changing which animal', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('fetches the new pack from the new directory', async () => {
    const s = stand([200])
    const set = settingsStub(true, 34, '/ginger/')
    const asked: string[] = []
    new PetOverlay({
      host: s.host,
      blocks: s.blocks,
      pack: PACK,
      settings: set,
      imageSource: {
        load: (url) => {
          asked.push(url)
          return IMAGES.load(url)
        },
      },
      raf: (cb) => {
        s.frames.push(cb)
        return s.frames.length
      },
      caf: () => {},
    })
    await vi.waitFor(() => expect(asked.some((u) => u.startsWith('/ginger/'))).toBe(true))
    set.set({ base: '/black/' })
    await vi.waitFor(() => expect(asked.some((u) => u.startsWith('/black/'))).toBe(true))
  })

  it('keeps the animal it has when the new one will not load', async () => {
    // Losing the pet you had because a colour is missing is a worse outcome
    // than staying on the old one.
    const s = stand([200])
    const set = settingsStub(true, 34, '/ginger/')
    new PetOverlay({
      host: s.host,
      blocks: s.blocks,
      pack: PACK,
      settings: set,
      imageSource: {
        load: (url) =>
          url.startsWith('/ginger/') ? IMAGES.load(url) : Promise.reject(new Error('missing')),
      },
      raf: (cb) => {
        s.frames.push(cb)
        return s.frames.length
      },
      caf: () => {},
    })
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(2)
    set.set({ base: '/nope/' })
    await new Promise((r) => setTimeout(r, 0))
    s.pump(1)
    expect(s.host.querySelector('.pet-layer')).not.toBeNull()
    expect(s.host.querySelector<HTMLElement>('.pet-sprite')!.style.backgroundImage).toContain(
      '/ginger/',
    )
  })
})

describe('news that arrives before the sprites do', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('is not lost when the animal is minted', async () => {
    // Sprites are fetched asynchronously and the terminal does not wait for
    // them. A command that starts in that window reached a pet about to be
    // replaced, and the replacement arrived knowing nothing about the build
    // it was supposed to be watching.
    const s = stand([200])
    let release!: (v: { width: number; height: number; alpha: Uint8ClampedArray }) => void
    const gate = new Promise<{ width: number; height: number; alpha: Uint8ClampedArray }>((r) => {
      release = r
    })
    const pet = new PetOverlay({
      host: s.host,
      blocks: s.blocks,
      pack: PACK,
      settings: settingsStub(),
      imageSource: { load: () => gate },
      // Pinned to the first entry of the watching menu, which for the
      // assistant's lane is sitting up.
      rng: () => 0,
      raf: (cb) => {
        s.frames.push(cb)
        return s.frames.length
      },
      caf: () => {},
    })
    pet.attendTo('agent')
    const width = CELL * 2
    const alpha = new Uint8ClampedArray(width * CELL)
    for (let f = 0; f < 2; f++)
      for (let y = 5; y < 9; y++)
        for (let x = 3; x < 7; x++) alpha[y * width + (f * CELL + x)] = 255
    release({ width, height: CELL, alpha })
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    // Still watching: the animal that landed knows a command is in flight,
    // so it settles rather than wandering off.
    expect(pet.playing).toBe('sitting')
  })
})

describe('ledges keep their names', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('a block that arrives later never inherits another ledge’s identity', async () => {
    // The counter used to be reset per sweep and advanced only for unmarked
    // elements, so the next new block was handed an id another element
    // already held. The pet then TELEPORTED onto it instead of falling —
    // which is the one thing the identity exists to prevent.
    const s = stand([150, 300])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(2)

    addBlock(s, 450)
    addBlock(s, 500)
    await new Promise((r) => setTimeout(r, 0))
    s.pump(0.3)

    const ids = [...s.blocks.querySelectorAll<HTMLElement>('.cmd-block')].map(
      (e) => e.dataset.petLedge,
    )
    expect(new Set(ids).size).toBe(ids.length)
    expect(ids.every((v) => v !== undefined)).toBe(true)
  })

  it('an element keeps the name it was given across sweeps', async () => {
    const s = stand([150])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(2)
    const first = s.blocks.querySelector<HTMLElement>('.cmd-block')!.dataset.petLedge
    addBlock(s, 400)
    await new Promise((r) => setTimeout(r, 0))
    s.pump(0.3)
    expect(s.blocks.querySelector<HTMLElement>('.cmd-block')!.dataset.petLedge).toBe(first)
  })
})

describe('the composer is not ground (spec §5.5)', () => {
  it('no default ledge selector matches anything inside the composer', () => {
    const pane = document.createElement('div')
    pane.className = 'pane active'
    document.body.append(pane)
    const ed = new CommandEditor({ submit: vi.fn(), cancel: vi.fn() })
    ed.mount(pane)
    ed.show()
    ed.setLocation('root@host')
    ed.setModelChip({ kind: 'ready', agentId: 'openrouter', model: 'm-a' })
    for (const { selector } of DEFAULT_LEDGES) {
      const inside = [...document.querySelectorAll(selector)].filter((el) => ed.root.contains(el))
      expect(inside, selector).toEqual([])
    }
    ed.dispose()
    pane.remove()
  })
})

describe('a sweep reads only the ground on the screen (nocx-2v80t.3.35)', () => {
  /** The browser's own record of which elements are on the screen, played by
   *  the test: it says which of the observed elements intersect. */
  class ScreenWatch {
    static current: ScreenWatch | null = null
    readonly watched = new Set<Element>()
    constructor(private readonly cb: IntersectionObserverCallback) {
      ScreenWatch.current = this
    }
    /** Waiters on the watched set, each settled by the observe or unobserve
     *  that makes `el`'s membership what it asked for. */
    private readonly waiters: Array<{ el: Element; watched: boolean; done: () => void }> = []
    observe(el: Element): void {
      this.watched.add(el)
      this.settle()
    }
    unobserve(el: Element): void {
      this.watched.delete(el)
      this.settle()
    }
    /** Resolves once `el` is (or is no longer) watched — the observable change
     *  the overlay's mutation handling makes, not a turn of the event loop. */
    until(el: Element, watched: boolean): Promise<void> {
      return new Promise((done) => {
        this.waiters.push({ el, watched, done })
        this.settle()
      })
    }
    private settle(): void {
      for (const w of [...this.waiters]) {
        if (this.watched.has(w.el) !== w.watched) continue
        this.waiters.splice(this.waiters.indexOf(w), 1)
        w.done()
      }
    }
    disconnect(): void {
      this.watched.clear()
    }
    show(onScreen: readonly Element[]): void {
      const entries = [...this.watched].map(
        (target) =>
          ({ target, isIntersecting: onScreen.includes(target) }) as IntersectionObserverEntry,
      )
      this.cb(entries, this as unknown as IntersectionObserver)
    }
  }

  beforeEach(() => {
    document.body.innerHTML = ''
    vi.stubGlobal('IntersectionObserver', ScreenWatch)
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    ScreenWatch.current = null
  })

  it('only visits a bounded number of transcript children above the screen', async () => {
    // A sweep that measured every block cost more with every block the
    // transcript held — 1,500 rectangles at 500 blocks, 34 ms in WebKit, a
    // dropped frame every sixth frame of a scroll. Only a ledge on the screen
    // can be stood on, so only those are read. Counted, not timed.
    const readsPerSweep: number[] = []
    for (const above of [1, 50, 500]) {
      const s = stand([])
      const stack = document.createElement('div')
      stack.className = 'scrollback-inner'
      stack.getBoundingClientRect = () => rect(0, -10_000 - above * 50, 600, 340)
      s.blocks.appendChild(stack)
      const reads = { n: 0 }
      const counted = (top: number): HTMLElement => {
        const b = addBlock(s, top)
        stack.appendChild(b)
        const own = b.getBoundingClientRect.bind(b)
        b.getBoundingClientRect = () => {
          reads.n++
          return own()
        }
        return b
      }
      for (let i = above; i > 0; i--) counted(-10_000 - i * 50)
      const onScreen = [counted(150), counted(300)]
      const pet = overlayOn(s)
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      ScreenWatch.current?.show(onScreen)
      // Something moved — a scroll, a new row — so the next frame sweeps.
      pet.invalidate()
      reads.n = 0
      s.pump(0.2)
      readsPerSweep.push(reads.n)
      // And the ground it did read is the ground on the screen: the animal
      // still comes to rest on a block.
      s.pump(3)
      expect(onScreen.map((b) => b.dataset.petLedge).every((id) => id !== undefined)).toBe(true)
      s.host.remove()
    }
    expect(readsPerSweep[0]).toBeGreaterThan(0)
    // A SEARCH, not a scan. The contract this test was written for is that a
    // sweep does not cost the length of the transcript — 1,500 rectangles per
    // sweep at 500 blocks is the 34 ms WebKit frame it bought. Finding the
    // band among N flow children costs log2(N) rectangles (nine more at 500
    // blocks), which is what keeps the exact figure from being constant and
    // the cost from being the transcript's. The rows inside the band are the
    // only thing measured, and those are on the screen.
    for (const reads of readsPerSweep) expect(reads).toBeLessThan(40)
    expect(readsPerSweep[2]).toBeLessThan(readsPerSweep[0] + 12)
  })

  it('only visits a bounded number of transcript children below the sill', async () => {
    for (const below of [1, 50, 500]) {
      const s = stand([])
      const stack = document.createElement('div')
      stack.className = 'scrollback-inner'
      stack.getBoundingClientRect = () => rect(0, 100, 600, 1000 + below * 50)
      s.blocks.appendChild(stack)
      const visible = addBlock(s, 310)
      stack.appendChild(visible)
      const reads = vi.fn()
      for (let i = 0; i < below; i++) {
        const block = addBlock(s, 1000 + i * 50)
        const bounds = block.getBoundingClientRect.bind(block)
        block.getBoundingClientRect = () => {
          reads()
          return bounds()
        }
        stack.appendChild(block)
      }
      const childNodes = stack.childNodes
      const visits = vi.fn()
      Object.defineProperty(stack, 'childNodes', {
        get() {
          return new Proxy(childNodes, {
            get(nodes, key): unknown {
              if (key === Symbol.iterator) {
                return function* () {
                  for (const node of nodes) {
                    visits()
                    yield node
                  }
                }
              }
              return Reflect.get(nodes, key)
            },
          })
        },
      })
      const composer = document.createElement('div')
      composer.className = 'nocx-editor'
      composer.getBoundingClientRect = () => rect(0, 360, 600, 400)
      s.blocks.appendChild(composer)

      const pet = overlayOn(s)
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      reads.mockClear()
      visits.mockClear()
      pet.invalidate()
      s.pump(0.2)
      // Count both rectangle reads and nodes the loop merely walked over.
      expect(reads.mock.calls.length + visits.mock.calls.length).toBeLessThan(16)
      pet.dispose()
      s.host.remove()
    }
  })

  it('a block that arrives on the screen becomes ground, and one that leaves is let go', async () => {
    const s = stand([150])
    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    // The overlay asks the browser what is on the screen at all.
    expect(ScreenWatch.current).not.toBeNull()
    const watch = ScreenWatch.current!
    const first = s.blocks.querySelector('.cmd-block')!
    expect(watch.watched.has(first)).toBe(true)

    const later = addBlock(s, 300)
    await watch.until(later, true)
    watch.show([first, later])
    s.pump(0.3)
    expect(later.dataset.petLedge).toBeDefined()

    later.remove()
    await watch.until(later, false)
    s.host.remove()
  })
})

describe('the ground keeps clear of what is drawn above it (nocx-2aa9o)', () => {
  beforeEach(() => {
    document.body.innerHTML = '<style>* { overflow-x: visible; overflow-y: visible; }</style>'
  })
  afterEach(() => {
    vi.restoreAllMocks()
  })

  /** Make every text node report this line. jsdom lays nothing out, so the one
   *  rectangle a real `Range` would find is stated here. */
  function textAt(box: { left: number; top: number; right: number; bottom: number }): void {
    vi.spyOn(Range.prototype, 'getClientRects').mockReturnValue([
      rect(box.left, box.top, box.right, box.bottom),
    ] as unknown as DOMRectList)
  }

  /** A pane whose transcript ends in one row and whose composer sits below it,
   *  the way the shipped layout does: the sill is the composer's own top edge
   *  minus the gap the terrain keeps from it. */
  async function paneWithRow(
    row: {
      readonly right: number
      readonly clip: boolean
      readonly shelf?: number
      readonly perch?: boolean
    },
    height = 34,
  ): Promise<{ s: Stand; bodyLeft: () => number }> {
    const s = stand([])
    const block = document.createElement('div')
    block.getBoundingClientRect = () => rect(0, 300, 600, 390)
    const line = document.createElement('div')
    line.textContent = '1097 input · 39 output · 10240 from cache'
    line.getBoundingClientRect = () => rect(0, 366, row.right, 382)
    if (row.clip) line.style.overflowX = 'hidden'
    block.appendChild(line)
    s.blocks.appendChild(block)
    const composer = document.createElement('div')
    composer.className = 'nocx-editor'
    composer.getBoundingClientRect = () => rect(0, 400, 600, 500)
    s.blocks.appendChild(composer)
    textAt({ left: 0, top: 366, right: row.clip ? 600 : row.right, bottom: 382 })
    if (row.shelf !== undefined) {
      const strip = document.createElement('div')
      strip.className = 'tabbar'
      strip.getBoundingClientRect = () => rect(0, 0, 600, row.shelf!)
      s.blocks.prepend(strip)
    }
    if (row.perch) {
      const perch = addBlock(s, 300)
      perch.getBoundingClientRect = () => rect(420, 300, 590, 340)
    }
    const pet = overlayOn(s, () => 0.99, settingsStub(true, height))
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    pet.invalidate()
    s.pump(0.2)
    return {
      s,
      bodyLeft: () => {
        const world = s.host.querySelector<HTMLElement>('.pet-world')!
        const match = /translate\((-?[\d.]+)px/.exec(world.style.transform)
        return Number(match?.[1] ?? 'NaN')
      },
    }
  }

  it('moves the sill off a row the transcript drew over it', async () => {
    // The row ends at x 300, so the sill keeps the room to its right and the
    // animal is placed there — half a body plus the ledge inset clear of the
    // last glyph (the body is 34 wide at this size).
    const trimmed = await paneWithRow({ right: 300, clip: false })
    const beside = trimmed.bodyLeft()
    expect(beside).toBeGreaterThan(300)
    trimmed.s.host.remove()
  })

  it('uses a clear block edge when the sill is occupied and the shelf is too short', async () => {
    const { s } = await paneWithRow({ right: 600, clip: false, shelf: 44, perch: true }, 96)
    s.pump(3)
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    const top = Number(/translate\([-\d.]+px, ([-\d.]+)px\)/.exec(world.style.transform)![1])
    expect(world.hidden).toBe(false)
    expect(top + 96).toBeCloseTo(300, 0)
  })

  it('keeps the occupied sill clear until there is room to draw again', async () => {
    const { s } = await paneWithRow({ right: 600, clip: false, shelf: 44 }, 96)
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    expect(world.hidden).toBe(true)

    // Supply a clear, tall enough ledge on the next layout sweep.
    addBlock(s, 300)
    await vi.waitFor(() => {
      s.pump(0.2)
      expect(world.hidden).toBe(false)
    })
  })

  it('ignores hidden text in the band over an active block', async () => {
    const s = stand([300])
    const line = document.createElement('div')
    line.style.visibility = 'hidden'
    line.textContent = 'A long line in an inactive pane'
    const hiddenBox = () => rect(0, 280, 600, 295)
    line.getBoundingClientRect = hiddenBox
    const hiddenPane = document.createElement('div')
    hiddenPane.className = 'pane'
    hiddenPane.style.visibility = 'hidden'
    hiddenPane.getBoundingClientRect = hiddenBox
    hiddenPane.appendChild(line)
    s.host.prepend(hiddenPane)
    const hiddenRow = line.cloneNode(true) as HTMLElement
    hiddenRow.getBoundingClientRect = hiddenBox
    s.blocks.prepend(hiddenRow)
    textAt({ left: 0, top: 280, right: 600, bottom: 295 })

    overlayOn(s)
    await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
    s.pump(3)
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    const top = Number(/translate\([-\d.]+px, ([-\d.]+)px\)/.exec(world.style.transform)![1])
    expect(top + 34).toBeCloseTo(300, 0)
  })

  it('ignores text its own box clips away', async () => {
    // A Meta in a narrow panel ends at x 120 while the glyph run its Range
    // reports reaches 600. The rest is not on the screen, so it must not push
    // the animal off ground a person can see: the sill keeps the room right of
    // 120 and the animal is placed there.
    const clipped = await paneWithRow({ right: 120, clip: true })
    expect(clipped.bodyLeft()).toBeGreaterThan(120)
    clipped.s.host.remove()
  })

  it('clears the ledge underfoot when in-place Text growth covers its band', async () => {
    const s = stand([200])
    const line = document.createElement('span')
    const text = document.createTextNode('hi')
    line.append(text)
    let textRight = 100
    line.getBoundingClientRect = () => rect(0, 170, textRight, 195)
    s.blocks.prepend(line)
    vi.spyOn(Range.prototype, 'getClientRects').mockImplementation(
      () => [rect(0, 170, textRight, 195)] as unknown as DOMRectList,
    )

    const overlay = overlayOn(s)
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      // Let the pet land on the block at y = 200 and establish `_standingOn`.
      s.pump(3)
      // Trigger a sweep so `_lastSweep` is right now (next full sweep gated by
      // SWEEP_INTERVAL_MS = 100ms), while the pet is already standing on the ledge.
      overlay.invalidate()
      s.pump(1 / 60)
      const world = s.host.querySelector<HTMLElement>('.pet-world')!
      const yOf = () =>
        Number(/translate\([-\d.]+px, ([-\d.]+)px\)/.exec(world.style.transform)![1]) + 34
      expect(yOf()).toBeCloseTo(200, 0)

      // Append to the same Text node (characterData, no scroll, no childList)
      // so the text now spans the whole ledge width. Even before the 100ms
      // full-sweep interval elapses, `_follow()` refreshes the covered bounds
      // and drops the pet off the newly covered ledge.
      textRight = 600
      text.appendData(' — more words covering the entire ledge')
      await Promise.resolve()
      s.pump(0.05)
      expect(yOf()).toBeGreaterThan(200)
    } finally {
      overlay.dispose()
    }
  })

  it('measures underfoot ink once per invalidation across follow frames', async () => {
    const s = stand([200])
    const answer = document.createElement('div')
    answer.getBoundingClientRect = () => rect(0, 0, 600, 195)
    let rowReads = 0
    const rowBounds = [rect(0, 0, 600, 80), rect(0, 80, 600, 160), rect(0, 170, 100, 195)]
    let textRight = 100
    const text = document.createTextNode('hi')
    const rows = rowBounds.map((bounds, index) => {
      const row = document.createElement('div')
      row.getBoundingClientRect = () => {
        rowReads++
        return index === 2 ? rect(0, 170, textRight, 195) : bounds
      }
      if (index === 2) row.append(text)
      answer.append(row)
      return row
    })
    s.blocks.prepend(answer)
    let rangeReads = 0
    vi.spyOn(Range.prototype, 'getClientRects').mockImplementation(() => {
      rangeReads++
      return [rect(0, 170, textRight, 195)] as unknown as DOMRectList
    })

    const overlay = overlayOn(s)
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      s.pump(3)
      // Anchor `_lastSweep` right now while the pet is standing on the block.
      overlay.invalidate()
      s.pump(1 / 60)
      const world = s.host.querySelector<HTMLElement>('.pet-world')!
      const yOf = () =>
        Number(/translate\([-\d.]+px, ([-\d.]+)px\)/.exec(world.style.transform)![1]) + 34
      expect(yOf()).toBeCloseTo(200, 0)

      rowReads = 0
      rangeReads = 0
      // One scroll right after a full sweep leaves `_stale` true until the next
      // 100ms sweep. Across four follow frames (~67ms), underfoot ink must be
      // measured only once rather than re-scanning every answer row each frame.
      s.blocks.dispatchEvent(new Event('scroll'))
      s.pump(4 / 60)
      expect(rowReads).toBe(rows.length)
      expect(rangeReads).toBe(1)
      expect(yOf()).toBeCloseTo(200, 0)

      // A subsequent in-place text edit before the 100ms sweep still refreshes
      // underfoot ink once and drops the pet when the ledge becomes covered.
      textRight = 600
      text.appendData(' — more words covering the entire ledge')
      await Promise.resolve()
      s.pump(1 / 60)
      expect(rowReads).toBe(rows.length * 2)
      expect(rangeReads).toBe(2)
      s.pump(2 / 60)
      expect(yOf()).toBeGreaterThan(200)
    } finally {
      overlay.dispose()
    }
  })
})

describe('the pet stays out of top status-card banners (nocx-vnmzv)', () => {
  beforeEach(() => {
    document.body.innerHTML = '<style>* { overflow-x: visible; overflow-y: visible; }</style>'
  })
  afterEach(() => {
    vi.restoreAllMocks()
  })

  function addTabbar(s: Stand, bottom = 42): HTMLElement {
    const strip = document.createElement('div')
    strip.className = 'tabbar'
    strip.getBoundingClientRect = () => rect(0, 0, 600, bottom)
    s.host.prepend(strip)
    return strip
  }

  function addBanner(
    s: Stand,
    wrapperClass: string | null,
    bounds: { left: number; top: number; right: number; bottom: number },
    withCard = true,
  ): HTMLElement {
    const bannerRect = () => rect(bounds.left, bounds.top, bounds.right, bounds.bottom)
    const card = document.createElement('div')
    card.className = 'ui-status-card'
    card.dataset.band = ''
    card.textContent = 'One command in this tab: neither running nor finished'
    card.getBoundingClientRect = bannerRect
    if (wrapperClass === null) {
      s.blocks.prepend(card)
      return card
    }
    const wrapper = document.createElement('div')
    wrapper.className = wrapperClass
    wrapper.getBoundingClientRect = bannerRect
    if (withCard) wrapper.appendChild(card)
    s.blocks.prepend(wrapper)
    return wrapper
  }

  function petBounds(s: Stand): {
    left: number
    top: number
    right: number
    bottom: number
  } {
    const world = s.host.querySelector<HTMLElement>('.pet-world')!
    const match = /translate\((-?[\d.]+)px, (-?[\d.]+)px\)/.exec(world.style.transform)!
    const left = Number(match[1])
    const top = Number(match[2])
    const width = Number.parseFloat(world.style.width)
    const height = Number.parseFloat(world.style.height)
    return { left, top, right: left + width, bottom: top + height }
  }

  it('keeps a falling pet clipped out of a top .ui-status-card under .tabbar and lands cleanly above it', async () => {
    const s = stand([])
    addTabbar(s, 42)
    addBanner(s, 'nocx-unreconciled-notice', {
      left: 0,
      top: 42,
      right: 600,
      bottom: 126,
    })
    const overlay = overlayOn({ ...s, blocks: s.host })
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
      // While falling or standing, the layer clips out the banner rectangle so no
      // falling/jumping frame can paint over the banner text.
      expect(layer.style.clipPath).toBe(
        'polygon(evenodd, 0px 0px, 600px 0px, 600px 400px, 0px 400px, 0px 0px, 0px 42px, 0px 126px, 600px 126px, 600px 42px, 0px 42px, 0px 0px)',
      )
      s.pump(3)
      const pet = petBounds(s)
      // On the tabbar underside shelf, feet rest at 42 — strictly above the banner.
      expect(pet.bottom).toBeLessThanOrEqual(42)
    } finally {
      overlay.dispose()
    }
  })

  it('refuses a block directly under a top banner so the pet never stands over its empty or text area', async () => {
    const s = stand([126, 240])
    // Fill tabbar so the pet cannot perch there and must fall past the banner.
    const tabbar = addTabbar(s, 42)
    tabbar.textContent = 'tab'
    vi.spyOn(Range.prototype, 'getClientRects').mockReturnValue([
      rect(0, 0, 600, 42),
    ] as unknown as DOMRectList)
    addBanner(s, null, { left: 0, top: 42, right: 600, bottom: 126 })
    const overlay = overlayOn({ ...s, blocks: s.host })
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      s.pump(3)
      const pet = petBounds(s)
      // Block at y=126 overlaps the banner (band 92..126), so the pet skips it
      // and lands on the clear block at y=240.
      expect(pet.bottom).toBeCloseTo(240, 0)
      expect(pet.top).toBeGreaterThanOrEqual(126)
    } finally {
      overlay.dispose()
    }
  })

  it('protects all top pane notice variants and clears the clip when removed', async () => {
    for (const wrapperClass of [
      'nocx-unreconciled-notice',
      'nocx-integration-notice',
      'nocx-publish-notice',
      'nocx-pane-error',
      'nocx-tool-surface-notice',
    ]) {
      document.body.innerHTML = '<style>* { overflow-x: visible; overflow-y: visible; }</style>'
      const s = stand([130, 260])
      const banner = addBanner(
        s,
        wrapperClass,
        { left: 0, top: 42, right: 600, bottom: 126 },
        false,
      )
      const overlay = overlayOn({ ...s, blocks: s.host })
      try {
        await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
        const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
        expect(layer.style.clipPath, wrapperClass).toContain('0px 42px, 0px 126px, 600px 126px')
        s.pump(3)
        expect(petBounds(s).bottom, wrapperClass).toBeCloseTo(260, 0)

        banner.remove()
        await Promise.resolve()
        s.pump(0.2)
        expect(layer.style.clipPath, wrapperClass).toBe('')
      } finally {
        overlay.dispose()
      }
    }
  })

  it('immediately drops a standing pet and clips a banner added before the next sweep', async () => {
    const s = stand([130, 280])
    const overlay = overlayOn({ ...s, blocks: s.host })
    try {
      await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
      s.pump(3)
      overlay.invalidate()
      s.pump(1 / 60)
      expect(petBounds(s).bottom).toBeCloseTo(130, 0)

      addBanner(s, 'nocx-integration-notice', {
        left: 0,
        top: 42,
        right: 600,
        bottom: 126,
      })
      await Promise.resolve()
      // Only 50ms — still inside the 100ms sweep cooldown.
      s.pump(0.05)
      const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
      expect(layer.style.clipPath).toContain('0px 42px, 0px 126px, 600px 126px')
      expect(petBounds(s).bottom).toBeGreaterThan(130)
    } finally {
      overlay.dispose()
    }
  })

  it('re-measures a visible StatusCard when ResizeObserver reports a font-swap height change', async () => {
    class ResizeWatch {
      static current: ResizeWatch | null = null
      readonly observed = new Set<Element>()
      constructor(private readonly cb: ResizeObserverCallback) {
        ResizeWatch.current = this
      }
      observe(el: Element): void {
        this.observed.add(el)
      }
      unobserve(el: Element): void {
        this.observed.delete(el)
      }
      disconnect(): void {
        this.observed.clear()
      }
      fire(targets: readonly Element[]): void {
        this.cb(
          targets.map((target) => ({ target }) as ResizeObserverEntry),
          this,
        )
      }
    }
    vi.stubGlobal('ResizeObserver', ResizeWatch)
    try {
      const s = stand([110, 260])
      const wrapper = document.createElement('div')
      wrapper.className = 'nocx-unreconciled-notice'
      let cardBottom = 96
      const disposeCard = render(
        () =>
          createComponent(StatusCard, {
            band: true,
            title: 'One command in this tab: neither running nor finished',
            description: 'Its session could not be checked.',
          }),
        wrapper,
      )
      const card = wrapper.querySelector<HTMLElement>('.ui-status-card')!
      wrapper.getBoundingClientRect = () => rect(0, 42, 600, cardBottom)
      card.getBoundingClientRect = () => rect(0, 42, 600, cardBottom)
      s.blocks.prepend(wrapper)

      const overlay = overlayOn({ ...s, blocks: s.host })
      try {
        await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
        const ro = ResizeWatch.current!
        expect(ro.observed.has(wrapper)).toBe(true)
        expect(ro.observed.has(card)).toBe(true)

        // Let the pet land on y=110 (band 76..110 overlaps card 42..96, so it
        // first lands on y=260; check initial clip matches 42..96).
        const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
        expect(layer.style.clipPath).toContain('0px 42px, 0px 96px, 600px 96px')

        // Now shrink the card first so y=110 is clear (42..70 -> band 76..110).
        cardBottom = 70
        ro.fire([card, wrapper])
        s.pump(3)
        overlay.invalidate()
        s.pump(1 / 60)
        expect(petBounds(s).bottom).toBeCloseTo(110, 0)
        expect(layer.style.clipPath).toContain('0px 42px, 0px 70px, 600px 70px')

        // Simulate font-display: swap wrapping the description onto another line:
        // no DOM mutation, no window resize, only the banner itself resized.
        cardBottom = 104
        ro.fire([card, wrapper])
        // Still inside the 100ms sweep cooldown (50ms).
        s.pump(0.05)
        expect(layer.style.clipPath).toContain('0px 42px, 0px 104px, 600px 104px')
        expect(petBounds(s).bottom).toBeGreaterThan(110)

        // Removing the banner must stop observing it.
        wrapper.remove()
        await Promise.resolve()
        expect(ro.observed.has(wrapper)).toBe(false)
        expect(ro.observed.has(card)).toBe(false)
      } finally {
        overlay.dispose()
        disposeCard()
      }
    } finally {
      vi.unstubAllGlobals()
      ResizeWatch.current = null
    }
  })

  it('tracks banner candidates via mutations instead of scanning #app on scroll frames', async () => {
    class ResizeWatch {
      static current: ResizeWatch | null = null
      readonly observed = new Set<Element>()
      constructor(private readonly cb: ResizeObserverCallback) {
        ResizeWatch.current = this
      }
      observe(el: Element): void {
        this.observed.add(el)
      }
      unobserve(el: Element): void {
        this.observed.delete(el)
      }
      disconnect(): void {
        this.observed.clear()
      }
      fire(targets: readonly Element[]): void {
        this.cb(
          targets.map((target) => ({ target }) as ResizeObserverEntry),
          this,
        )
      }
    }
    vi.stubGlobal('ResizeObserver', ResizeWatch)
    try {
      const s = stand([200])
      const backgroundPane = document.createElement('div')
      backgroundPane.className = 'pane'
      const backgroundCard = document.createElement('div')
      backgroundCard.className = 'ui-status-card'
      let backgroundReads = 0
      backgroundCard.getBoundingClientRect = () => {
        backgroundReads++
        return rect(0, 42, 600, 120)
      }
      backgroundPane.appendChild(backgroundCard)
      s.host.appendChild(backgroundPane)

      const overlay = overlayOn({ ...s, blocks: s.host })
      try {
        await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
        s.pump(3)
        overlay.invalidate()
        s.pump(1 / 60)
        // Background banner is neither observed nor measured while inactive.
        expect(ResizeWatch.current!.observed.has(backgroundCard)).toBe(false)
        expect(backgroundReads).toBe(0)

        const querySpy = vi.spyOn(s.host, 'querySelectorAll')
        // Repeated scroll events right after a sweep trigger `_follow()` on each
        // frame without rescanning `#app` for the six banner selectors.
        for (let i = 0; i < 4; i++) {
          s.blocks.dispatchEvent(new Event('scroll'))
          s.pump(1 / 60)
        }
        expect(querySpy).not.toHaveBeenCalled()
        expect(backgroundReads).toBe(0)

        // Switching to the pane that holds a banner discovers, observes, and clips it
        // without rescanning `#app` for the banner selectors.
        s.blocks.classList.remove('active')
        backgroundPane.classList.add('active')
        await Promise.resolve()
        querySpy.mockClear()
        s.pump(0.05)
        const bannerQueries = querySpy.mock.calls.filter(
          ([sel]) => sel.includes('status-card') || sel.includes('notice') || sel.includes('error'),
        )
        expect(bannerQueries).toEqual([])
        expect(ResizeWatch.current!.observed.has(backgroundCard)).toBe(true)
        expect(backgroundReads).toBeGreaterThan(0)
        const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
        expect(layer.style.clipPath).toContain('0px 42px, 0px 120px, 600px 120px')

        // Switching away again untracks and unobserves the banner and clears the clip.
        backgroundPane.classList.remove('active')
        s.blocks.classList.add('active')
        await Promise.resolve()
        s.pump(0.05)
        expect(ResizeWatch.current!.observed.has(backgroundCard)).toBe(false)
        expect(layer.style.clipPath).toBe('')
      } finally {
        overlay.dispose()
      }
    } finally {
      vi.unstubAllGlobals()
      ResizeWatch.current = null
    }
  })

  it('refreshes banner clip when document.fonts finishes loading', async () => {
    const listeners = new Map<string, Set<EventListener>>()
    const fakeFonts = {
      addEventListener(type: string, cb: EventListener) {
        const set = listeners.get(type) ?? new Set()
        set.add(cb)
        listeners.set(type, set)
      },
      removeEventListener(type: string, cb: EventListener) {
        listeners.get(type)?.delete(cb)
      },
    }
    const prev = Object.getOwnPropertyDescriptor(document, 'fonts')
    Object.defineProperty(document, 'fonts', { configurable: true, value: fakeFonts })
    try {
      const s = stand([])
      let top = 42
      let bottom = 100
      const card = document.createElement('div')
      card.className = 'ui-status-card'
      card.getBoundingClientRect = () => rect(0, top, 600, bottom)
      s.blocks.prepend(card)

      const overlay = overlayOn({ ...s, blocks: s.host })
      try {
        await vi.waitFor(() => expect(s.frames.length).toBeGreaterThan(0))
        const layer = s.host.querySelector<HTMLElement>('.pet-layer')!
        expect(layer.style.clipPath).toContain('0px 42px, 0px 100px, 600px 100px')

        // A sibling above shifted the card down without changing its own size.
        top = 54
        bottom = 112
        for (const cb of listeners.get('loadingdone') ?? []) cb(new Event('loadingdone'))
        s.pump(0.05)
        expect(layer.style.clipPath).toContain('0px 54px, 0px 112px, 600px 112px')
      } finally {
        overlay.dispose()
      }
      expect(listeners.get('loadingdone')?.size ?? 0).toBe(0)
    } finally {
      if (prev) Object.defineProperty(document, 'fonts', prev)
      else delete (document as { fonts?: unknown }).fonts
    }
  })
})
