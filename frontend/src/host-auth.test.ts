import { describe, it, expect } from 'vitest'
import { describeHostAuth, type SSHProfile } from './profiles'

// The one description of "how this connection authenticates" (ALX-3576 §1).
// Both the Connections list and, later, Quick Connect read it; a second
// derivation anywhere is the defect this file exists to prevent.
function profile(options: SSHProfile['options'], name = 'shady@macmini'): SSHProfile {
  return { id: 'ssh:1', type: 'ssh', name, options }
}

describe('describeHostAuth', () => {
  it('names a bound Vault key', () => {
    const auth = describeHostAuth(profile({ host: 'macmini', keySecret: 'sec:key' }))
    expect(auth).toEqual({ label: 'Vault key', tone: 'info' })
  })

  it('names a bound Vault password', () => {
    const auth = describeHostAuth(profile({ host: 'macmini', passwordSecret: 'sec:pass' }))
    expect(auth).toEqual({ label: 'Vault password', tone: 'info' })
  })

  it('names a key on disk and carries the key file basename as its detail', () => {
    const auth = describeHostAuth(
      profile({ host: 'macmini', keyPath: '/home/shady/.ssh/id_ed25519_sk' }),
    )
    expect(auth).toEqual({
      label: 'Key file',
      tone: 'neutral',
      detail: 'id_ed25519_sk',
    })
  })

  it('names a key file outside a unix path too', () => {
    const auth = describeHostAuth(profile({ host: 'macmini', keyPath: 'C:\\keys\\work.key' }))
    expect(auth.label).toBe('Key file')
    expect(auth.detail).toBe('work.key')
  })

  it('names the SSH agent when the mode is agent', () => {
    expect(describeHostAuth(profile({ host: 'macmini', auth: 'agent' }))).toEqual({
      label: 'SSH agent',
      tone: 'neutral',
    })
  })

  it('names a typed password when the mode is password and nothing is stored', () => {
    expect(describeHostAuth(profile({ host: 'macmini', auth: 'password' }))).toEqual({
      label: 'Password',
      tone: 'neutral',
    })
  })

  it('prefers the stored password over the password mode', () => {
    expect(
      describeHostAuth(profile({ host: 'macmini', auth: 'password', passwordSecret: 'sec:pass' }))
        .label,
    ).toBe('Vault password')
  })

  it('names keyboard-interactive', () => {
    expect(describeHostAuth(profile({ host: 'macmini', auth: 'keyboardInteractive' })).label).toBe(
      'Interactive',
    )
  })

  it('an ordinary profile on a normal machine is Auto rather than an error', () => {
    // The "and on a normal machine it succeeds" half: a profile with nothing
    // but a host is the common case, and it must describe itself instead of
    // returning nothing the row could draw.
    const auth = describeHostAuth(profile({ host: 'macmini' }))
    expect(auth.label).toBe('Auto')
    expect(auth.tone).toBe('neutral')
    expect(auth.detail).toBeUndefined()
  })

  it('an explicit publicKey mode answers with its key file, not a stale password', () => {
    // The password secret was bound under an earlier mode and the person has
    // since chosen a key file. The mode is the statement of what this
    // connection offers; a leftover binding is not.
    const auth = describeHostAuth(
      profile({
        host: 'macmini',
        auth: 'publicKey',
        keyPath: '/home/shady/.ssh/id_ed25519',
        passwordSecret: 'sec:old-pass',
      }),
    )
    expect(auth).toEqual({ label: 'Key file', tone: 'neutral', detail: 'id_ed25519' })
  })

  it('an explicit publicKey mode with no key is still described', () => {
    expect(describeHostAuth(profile({ host: 'macmini', auth: 'publicKey' })).label).toBe('Auto')
  })

  it('follows the active language', async () => {
    const { setActiveLocale } = await import('./i18n/locale-model')
    setActiveLocale('ru')
    try {
      expect(describeHostAuth(profile({ host: 'macmini', keySecret: 'sec:key' })).label).toBe(
        'Ключ из хранилища',
      )
    } finally {
      setActiveLocale('en')
    }
  })
})
