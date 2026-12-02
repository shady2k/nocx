// How a saved connection is named where a person has to read BOTH what they
// called it and where it goes (nocx-ouru5.1.2): the tab strip, and the
// composer's place line. One function, because the two surfaces saying it two
// ways is how the tab and the prompt start naming different things.
import { describe, expect, it } from 'vitest'
import { connectionLabel, nameRepeatsHost } from './connection-label'

describe('a saved connection’s name', () => {
  it('reads the name first and the host beside it', () => {
    expect(connectionLabel('Production', '10.0.0.5')).toBe('Production · 10.0.0.5')
  })

  it('leaves the host alone when the connection has no name', () => {
    // The owner's own words: "a connection with no name keeps the host alone".
    expect(connectionLabel('', '10.0.0.5')).toBe('10.0.0.5')
    expect(connectionLabel(undefined, '10.0.0.5')).toBe('10.0.0.5')
    // A name of spaces is no name — printing " · host" would be a stray
    // separator for a connection somebody named with an empty field.
    expect(connectionLabel('   ', '10.0.0.5')).toBe('10.0.0.5')
  })

  // The owner's `macmini` connection is named after its own hostname, so the
  // tab and the composer both read `macmini · macmini` — one fact printed
  // twice, which reads as two machines that happen to share a name.
  it('does not repeat a name that is the host (nocx-ygfkq)', () => {
    expect(connectionLabel('macmini', 'macmini')).toBe('macmini')
    expect(connectionLabel(' macmini ', 'macmini')).toBe('macmini')
    // Only an EXACT repeat collapses: a name that merely contains the host is
    // still a different fact and is still said.
    expect(connectionLabel('macmini-prod', 'macmini')).toBe('macmini-prod · macmini')
  })

  it('says nothing when there is no host to say — a local pane is not a connection', () => {
    expect(connectionLabel(undefined, '')).toBe('')
    expect(connectionLabel('Production', '')).toBe('')
  })
})

// The composer drops the same duplicate BEFORE it hands the name to
// PromptContext: it draws the name and the host as two parts of one line, so
// the rule has to answer for the spellings that line prints — the bare host a
// tab's title carries, and the `user@host` a prompt on the far side shows
// (nocx-ygfkq, review finding 5).
describe('a name that is the machine said again', () => {
  it('is a repeat of the bare host, the qualified prompt line, or nothing at all', () => {
    expect(nameRepeatsHost('macmini', 'macmini', 'dev@macmini')).toBe(true)
    expect(nameRepeatsHost('dev@macmini', 'macmini', 'dev@macmini')).toBe(true)
    expect(nameRepeatsHost(' macmini ', 'macmini')).toBe(true)
    expect(nameRepeatsHost('', 'macmini')).toBe(true)
    expect(nameRepeatsHost(undefined, 'macmini')).toBe(true)
  })

  it('is a different fact when it names anything else', () => {
    expect(nameRepeatsHost('macmini-prod', 'macmini', 'dev@macmini')).toBe(false)
    expect(nameRepeatsHost('pi', 'macmini', 'dev@macmini')).toBe(false)
    // An empty host is not a spelling of anything: a local pane must not make
    // every name look like a repeat.
    expect(nameRepeatsHost('Production', '')).toBe(false)
  })
})
