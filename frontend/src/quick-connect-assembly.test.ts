// @vitest-environment node
// The quick-connect host assembly (bead nocx-n9i6) — the shared derivation
// of "which hosts do I know" that quick-connect.tsx renders and
// suggest/host-provider.ts routes. Its behaviour is specified by those two
// suites; this file pins the one thing the old shape could not express: the
// degraded-resolver condition travels as typed data, not as a label that has
// to be parsed back out.
import { describe, expect, it } from 'vitest'
import { aliasRows, profileRows } from './quick-connect-assembly'
import type { SSHProfile } from './profiles'

describe('quick-connect host assembly', () => {
  it('the degraded condition is typed data, not a parsed label', () => {
    // The old shape carried the reason only inside the row's human-facing
    // label (`SSH config: ${reason}`) and host-provider recovered it with a
    // string-prefix slice. The assembly answers with the condition itself —
    // no human-facing string is involved anywhere on the path.
    const { degraded } = aliasRows({
      profiles: [],
      aliases: [],
      unavailable: { reason: 'no-ssh-binary', detail: 'ssh not found' },
    })
    expect(degraded).toEqual({ reason: 'no-ssh-binary', detail: 'ssh not found' })
  })
})

/* ── The row that tells two connections apart (ALX-3577 §2) ────────────
 *
 * The owner's screenshot had two rows reading `shady@macmini` — the host
 * twice, `macmini` under it, nothing about how either one signs in. These
 * cases pin the facts the row has to carry instead: the second line never
 * repeats the address, the group and the jump host are part of it, and the
 * method is the ONE description of it (profiles.describeHostAuth), not a
 * second branch of key/password/keyPath here.
 */

function profile(overrides: Partial<SSHProfile> & { options: SSHProfile['options'] }): SSHProfile {
  return {
    id: overrides.id ?? `ssh:custom:${overrides.options.host}:uuid`,
    type: 'ssh',
    name: overrides.name ?? 'macmini',
    group: overrides.group,
    options: overrides.options,
  }
}

describe('profileRows — the facts a row carries', () => {
  it('never repeats the host in the second line', () => {
    // The defect: `shady@macmini   macmini`.
    const [row] = profileRows([
      profile({ name: 'macmini', options: { host: 'macmini', user: 'shady' } }),
    ])
    expect(row.label).toBe('shady@macmini')
    expect(row.subtitle).toBeUndefined()
  })

  it('shows the profile name when it says something the address does not', () => {
    const [row] = profileRows([
      profile({ name: 'Home', options: { host: 'macmini', user: 'shady' } }),
    ])
    expect(row.subtitle).toBe('Home')
  })

  it('carries the group path and the jump host as typed facts', () => {
    const groups = [
      { id: 'g-home', name: 'Home' },
      { id: 'g-lab', name: 'Lab', parentGroupId: 'g-home' },
    ]
    const [row] = profileRows(
      [
        profile({
          name: 'macmini',
          group: 'g-lab',
          options: { host: 'macmini', user: 'shady', jumpHost: 'ssh:custom:bastion:uuid' },
        }),
        profile({
          id: 'ssh:custom:bastion:uuid',
          name: 'bastion',
          options: { host: 'bastion.example.com', user: 'root' },
        }),
      ],
      groups,
    )
    expect(row.subtitle).toBe('Home / Lab · via bastion')
  })

  it('names the method from the one description of it', () => {
    const [vault, key, agent] = profileRows([
      profile({ id: 'a', options: { host: 'a', user: 'me', keySecret: 'sec:key' } }),
      profile({
        id: 'b',
        options: { host: 'b', user: 'me', keyPath: '/home/me/.ssh/work_ed25519' },
      }),
      profile({ id: 'c', options: { host: 'c', user: 'me', auth: 'agent' } }),
    ])
    expect(vault.method).toBe('Vault key')
    expect(key.method).toBe('Key file')
    expect(agent.method).toBe('SSH agent')
  })

  it('spells a non-standard port in what a person reads, never in what ssh takes', () => {
    // `ssh host:2222` is not a port — completion inserts `label` verbatim, so
    // the port reaches the picker and stops there.
    const [row] = profileRows([
      profile({ name: 'backup', options: { host: 'macmini', user: 'shady', port: 2222 } }),
    ])
    expect(row.displayLabel).toBe('shady@macmini:2222')
    expect(row.label).toBe('shady@macmini')
  })

  it('says nothing about the default port', () => {
    const [row] = profileRows([profile({ options: { host: 'macmini', user: 'shady', port: 22 } })])
    expect(row.displayLabel).toBe('shady@macmini')
  })

  it('separates two profiles on one address by the key file when both use one', () => {
    // Two Key file profiles on one destination read as clones once the method
    // is the right-hand column: the key's name is the only fact that differs.
    const rows = profileRows([
      profile({
        id: 'k1',
        name: 'macmini',
        options: { host: 'macmini', user: 'shady', keyPath: '/keys/home_ed25519' },
      }),
      profile({
        id: 'k2',
        name: 'macmini',
        options: { host: 'macmini', user: 'shady', keyPath: '/keys/work_ed25519' },
      }),
    ])
    expect(rows.map((r) => r.subtitle)).toEqual(['home_ed25519', 'work_ed25519'])
  })

  it('still shows the name of each profile when two names share one address', () => {
    const rows = profileRows([
      profile({ id: 'n1', name: 'macmini', options: { host: 'macmini', user: 'shady' } }),
      profile({ id: 'n2', name: 'macmini (backup)', options: { host: 'macmini', user: 'shady' } }),
    ])
    expect(rows.map((r) => r.subtitle)).toEqual([undefined, 'macmini (backup)'])
  })
})

describe('aliasRows — the same row shape as a saved connection', () => {
  it("spells the alias's own port and keeps the dialable label clean", () => {
    const { aliases } = aliasRows({
      profiles: [],
      aliases: [
        { alias: 'proxmox', hostName: '192.168.0.20', user: 'root', port: 2222 },
        { alias: 'ct-ziti', hostName: 'ct-ziti', user: 'root' },
      ],
      unavailable: null,
    })
    expect(aliases[0].label).toBe('root@proxmox')
    expect(aliases[0].displayLabel).toBe('root@proxmox:2222')
    expect(aliases[0].detail).toBe('192.168.0.20')
    expect(aliases[1].displayLabel).toBe('root@ct-ziti')
    expect(aliases[1].detail).toBeUndefined()
  })
})
