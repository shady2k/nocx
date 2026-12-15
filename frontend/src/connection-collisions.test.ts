import { describe, it, expect } from 'vitest'
import { findConnectionCollisions, uniqueProfileName } from './connection-collisions'
import type { SSHAliasEntry, SSHProfile } from './profiles'

// What a saved profile is saved as, when nothing has been typed — the shape
// the editor holds while the person fills it in.
function draft(patch: Partial<SSHProfile['options']> = {}, name = 'macmini'): SSHProfile {
  return { id: '', type: 'ssh', name, options: { host: 'macmini', ...patch } }
}

function saved(id: string, name: string, options: Partial<SSHProfile['options']> = {}): SSHProfile {
  return { id, type: 'ssh', name, options: { host: 'macmini', ...options } }
}

function alias(patch: Partial<SSHAliasEntry> = {}): SSHAliasEntry {
  return { alias: 'macmini', hostName: '192.168.0.25', ...patch }
}

describe('findConnectionCollisions', () => {
  it('sees the same target when the draft leaves the port unset', () => {
    const existing = saved('ssh:1', 'macmini', { port: 22, user: 'shady' })
    const found = findConnectionCollisions(draft({ user: 'shady' }, 'macmini-work'), [existing], [])
    expect(found.target?.id).toBe('ssh:1')
  })

  it('treats an explicit 22 and no port as the same destination', () => {
    const existing = saved('ssh:1', 'macmini', { port: 22 })
    expect(findConnectionCollisions(draft({ port: 22 }), [existing], []).target?.id).toBe('ssh:1')
    expect(findConnectionCollisions(draft({ port: 0 }), [existing], []).target?.id).toBe('ssh:1')
  })

  it('keeps a deliberate second port apart', () => {
    const existing = saved('ssh:1', 'macmini-lan', { port: 2222, user: 'shady' })
    const found = findConnectionCollisions(draft({ user: 'shady' }), [existing], [])
    expect(found.target).toBeUndefined()
  })

  it('matches the host and the user case-insensitively', () => {
    const existing = saved('ssh:1', 'macmini', { host: 'MacMini', user: 'Shady' })
    const found = findConnectionCollisions(
      draft({ host: 'macmini', user: 'shady' }),
      [existing],
      [],
    )
    expect(found.target?.id).toBe('ssh:1')
  })

  it('ignores the profile being edited', () => {
    const existing = saved('ssh:1', 'macmini', { user: 'shady' })
    const found = findConnectionCollisions({ ...existing, name: 'renamed' }, [existing], [])
    expect(found.target).toBeUndefined()
    expect(found.name).toBeUndefined()
  })

  it('reports a name reused by another profile even when the target differs', () => {
    const existing = saved('ssh:1', 'MacMini', { host: 'elsewhere', port: 2222 })
    const found = findConnectionCollisions(draft({ host: 'macmini' }, 'macmini'), [existing], [])
    expect(found.name?.id).toBe('ssh:1')
  })

  it('calls a full visual clone — same target and same name — a clone', () => {
    const existing = saved('ssh:1', 'macmini', { user: 'shady' })
    const found = findConnectionCollisions(draft({ user: 'shady' }, 'MacMini'), [existing], [])
    expect(found.cloneOf?.id).toBe('ssh:1')
  })

  it('does not call it a clone when only the target matches', () => {
    const existing = saved('ssh:1', 'macmini', { user: 'shady' })
    const found = findConnectionCollisions(draft({ user: 'shady' }, 'macmini-lan'), [existing], [])
    expect(found.cloneOf).toBeUndefined()
    expect(found.target?.id).toBe('ssh:1')
  })

  it('is not fooled by a profile that only shares the alias name', () => {
    // The saved profile is called `macmini` but dials another machine. It is
    // somebody's label, not a route into the alias, so the alias is still
    // uncovered — the comparison that used to decide this compared a profile's
    // name with its own host and answered "covered".
    const unrelated = saved('ssh:9', 'macmini', { host: '10.0.0.9', user: 'shady' })
    const found = findConnectionCollisions(
      draft({ host: 'macmini' }, 'another'),
      [unrelated],
      [alias()],
    )
    expect(found.alias?.alias).toBe('macmini')
  })

  it('points at the clone itself when a destination holds more than one profile', () => {
    // Two legitimate profiles on one host; the draft reuses the SECOND one's
    // name. `Open existing` must open that second row, not whichever profile
    // happens to be first at that destination.
    const first = saved('ssh:1', 'macmini', { user: 'shady', port: 22 })
    const second = saved('ssh:2', 'macmini-homelab', { user: 'shady', port: 22 })
    const found = findConnectionCollisions(
      draft({ user: 'shady' }, 'MacMini-Homelab'),
      [first, second],
      [],
    )
    expect(found.cloneOf?.id).toBe('ssh:2')
    expect(found.target?.id).toBe('ssh:2')
    expect(found.name?.id).toBe('ssh:2')
  })

  it('still reports a shared destination as only a warning when the names differ', () => {
    const first = saved('ssh:1', 'macmini', { user: 'shady', port: 22 })
    const second = saved('ssh:2', 'macmini-homelab', { user: 'shady', port: 22 })
    const found = findConnectionCollisions(
      draft({ user: 'shady' }, 'macmini-office'),
      [first, second],
      [],
    )
    expect(found.cloneOf).toBeUndefined()
    expect(found.target?.id).toBe('ssh:1')
  })

  it('points at the live ~/.ssh/config alias when no profile covers it', () => {
    const found = findConnectionCollisions(draft({ host: 'macmini' }), [], [alias()])
    expect(found.alias?.alias).toBe('macmini')
  })

  it('says nothing about an alias a profile already covers', () => {
    const existing = saved('ssh:1', 'macmini', { host: 'macmini' })
    const found = findConnectionCollisions(
      draft({ host: 'macmini' }, 'new one'),
      [existing],
      [alias()],
    )
    expect(found.alias).toBeUndefined()
  })

  it('reports nothing on an empty machine', () => {
    expect(findConnectionCollisions(draft({ host: 'fresh' }, 'fresh'), [], [])).toEqual({})
  })
})

describe('uniqueProfileName', () => {
  it('suffixes a name already taken', () => {
    const profiles = [saved('ssh:1', 'macmini')]
    expect(uniqueProfileName('macmini', profiles)).toBe('macmini (2)')
  })

  it('counts past the suffixes already taken', () => {
    const profiles = [saved('ssh:1', 'macmini'), saved('ssh:2', 'macmini (2)')]
    expect(uniqueProfileName('macmini', profiles)).toBe('macmini (3)')
  })

  it('makes room for a free numbered suffix without splitting Unicode characters', () => {
    const name = '🧪'.repeat(200)
    const profiles = Array.from({ length: 8 }, (_, index) =>
      saved(`ssh:${index}`, `${'🧪'.repeat(196)} (${index + 2})`),
    )
    expect(uniqueProfileName(name, profiles, { alwaysSuffix: true })).toBe(
      `${'🧪'.repeat(195)} (10)`,
    )
  })

  it('keeps a free name as it is', () => {
    expect(uniqueProfileName('macmini', [saved('ssh:1', 'other')])).toBe('macmini')
  })
})
