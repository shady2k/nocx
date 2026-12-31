import { test, type TestContext } from 'node:test'
import assert from 'node:assert/strict'
import { spawn as realSpawn, type ChildProcess } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import {
  chmodSync,
  existsSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync as realRmSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import ts from 'typescript'

// The harness pieces the SSH panel scenarios stand on that live beside the
// fixture (nocx-oalo1.6.3): the host identity, method recording, startup/stop
// ownership, and independent cleanup on failure.
//
// The module is loaded the way the other e2e unit tests load one — imports
// stripped, and the globals the tested functions need handed back. What is
// tested here is the fixture contract, not Playwright.
let currentStand = { sshd: '' }
let rmSyncHook: typeof realRmSync | null = null
const rmSyncWrapper: typeof realRmSync = (...args) => (rmSyncHook ?? realRmSync)(...args)
let spawnHook: typeof realSpawn | null = null
const spawnWrapper: typeof realSpawn = ((...args: Parameters<typeof realSpawn>) =>
  (spawnHook ?? realSpawn)(...args)) as typeof realSpawn
const realSetTimeout = globalThis.setTimeout
const realClearTimeout = globalThis.clearTimeout
let setTimeoutHook: typeof realSetTimeout | null = null
let clearTimeoutHook: ((id: ReturnType<typeof realSetTimeout> | undefined) => void) | null = null
globalThis.setTimeout = ((...args: Parameters<typeof realSetTimeout>) =>
  (setTimeoutHook ?? realSetTimeout)(...args)) as typeof realSetTimeout
globalThis.clearTimeout = ((id: ReturnType<typeof realSetTimeout> | undefined) =>
  (clearTimeoutHook ?? realClearTimeout)(id)) as typeof realClearTimeout

Object.assign(globalThis, {
  spawn: spawnWrapper,
  createHash,
  randomUUID,
  existsSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync: rmSyncWrapper,
  tmpdir,
  path,
  readStand: () => currentStand,
})
const source = readFileSync(new URL('./sshd-fixture.ts', import.meta.url), 'utf8')
const compiled = ts
  .transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ESNext },
  })
  .outputText.replace(/import .*? from .*?;\n/g, '')
const {
  cleanupAfterFailedStart,
  hostKeyFingerprint,
  recordHostMethod,
  removeDirsIndependently,
  startSshd,
  stopSshd,
} = await import(`data:text/javascript,${encodeURIComponent(compiled)}`)

async function ensureStopped(proc: ChildProcess): Promise<void> {
  if (proc.pid === undefined || proc.exitCode !== null || proc.signalCode !== null) return
  const exited = new Promise<void>((resolve) => {
    if (proc.exitCode !== null || proc.signalCode !== null) resolve()
    else proc.once('exit', () => resolve())
  })
  const hard = realSetTimeout(() => {
    if (proc.exitCode === null && proc.signalCode === null) {
      try {
        proc.kill('SIGKILL')
      } catch {
        // Already exited.
      }
    }
  }, 2_000)
  hard.unref?.()
  try {
    try {
      proc.kill('SIGTERM')
    } catch {
      // Already exited.
    }
    await exited
  } finally {
    realClearTimeout(hard)
  }
}

function makeFakeSshd(
  t: TestContext,
  scriptBody: string,
  onSpawn?: (proc: ChildProcess, args: readonly string[]) => void,
): { root: string; bin: string } {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-sshd-unit-'))
  const children: ChildProcess[] = []
  const prevSpawnHook = spawnHook
  spawnHook = ((command: string, args?: readonly string[], options?: unknown) => {
    const argv = args ?? []
    const proc = realSpawn(command, argv, options as never)
    // Register child shutdown when it is created, before any assertion can fail.
    children.push(proc)
    onSpawn?.(proc, argv)
    return proc
  }) as typeof realSpawn
  t.after(async () => {
    spawnHook = prevSpawnHook
    rmSyncHook = null
    setTimeoutHook = null
    clearTimeoutHook = null
    for (const proc of children) {
      await ensureStopped(proc)
    }
    realRmSync(root, { recursive: true, force: true })
  })
  const bin = path.join(root, 'fake-sshd.mjs')
  writeFileSync(bin, `#!/usr/bin/env node\n${scriptBody}\n`)
  chmodSync(bin, 0o755)
  currentStand = { sshd: bin }
  return { root, bin }
}

function waitForChildMarker(proc: ChildProcess, marker: string): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    let buffer = ''
    const cleanup = () => {
      proc.stdout?.off('data', onData)
      proc.off('exit', onExit)
      proc.off('error', onError)
    }
    const onData = (chunk: Buffer) => {
      buffer += chunk.toString()
      if (buffer.includes(marker)) {
        cleanup()
        resolve()
      }
    }
    const onExit = (code: number | null, signal: NodeJS.Signals | null) => {
      cleanup()
      reject(new Error(`fake sshd exited before ${marker.trim()} (${code ?? signal})`))
    }
    const onError = (error: Error) => {
      cleanup()
      reject(error)
    }
    proc.stdout?.on('data', onData)
    proc.once('exit', onExit)
    proc.once('error', onError)
  })
}

interface DeferredTimerState {
  callback: () => void
  ms: number
  handle: ReturnType<typeof realSetTimeout> | null
  cleared: boolean
}

function withDeferredReadyTimeout<T>(
  t: TestContext,
  expectedMs: number,
  fn: () => T,
): { result: T; arm: () => void } {
  const sentinel = { __unitReadyTimer: true } as unknown as ReturnType<typeof realSetTimeout>
  const stateBox: { value: DeferredTimerState | null } = { value: null }
  setTimeoutHook = ((callback: (...args: unknown[]) => void, ms?: number, ...args: unknown[]) => {
    if (stateBox.value === null) {
      stateBox.value = {
        callback: () => callback(...args),
        ms: ms ?? 0,
        handle: null,
        cleared: false,
      }
      return sentinel
    }
    return realSetTimeout(callback, ms, ...args)
  }) as typeof realSetTimeout
  clearTimeoutHook = (id) => {
    const state = stateBox.value
    if (id === sentinel && state !== null) {
      state.cleared = true
      if (state.handle !== null) realClearTimeout(state.handle)
      return
    }
    realClearTimeout(id)
  }
  t.after(() => {
    setTimeoutHook = null
    clearTimeoutHook = null
    const handle = stateBox.value?.handle
    if (handle !== null && handle !== undefined) realClearTimeout(handle)
  })
  let result: T
  try {
    result = fn()
  } finally {
    setTimeoutHook = null
  }
  assert.ok(stateBox.value !== null, 'startSshd did not schedule a READY timeout')
  assert.equal(stateBox.value.ms, expectedMs)
  const state = stateBox.value
  return {
    result,
    arm: () => {
      if (!state.cleared && state.handle === null) {
        state.handle = realSetTimeout(state.callback, state.ms)
      }
    },
  }
}

function isAlive(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ESRCH') return false
    throw error
  }
}

/** A page that answers the call it is given and remembers what it was asked —
 *  enough, because `recordHostMethod` speaks through `rpc`, whose only use of
 *  the page is `evaluate`. */
function recordingPage(): { page: unknown; calls: { method: string; params: unknown }[] } {
  const calls: { method: string; params: unknown }[] = []
  const page = {
    evaluate: (_fn: unknown, arg: { method: string; params: unknown }) => {
      calls.push({ method: arg.method, params: arg.params })
      return Promise.resolve({})
    },
  }
  return { page, calls }
}

test('the host fingerprint is the hash of the key blob, not of the algorithm name', () => {
  const blob = Buffer.from(Array.from({ length: 32 }, (_, i) => i))
  const line = `[127.0.0.1]:2222 ssh-ed25519 ${blob.toString('base64')}`
  const want = 'SHA256:' + createHash('sha256').update(blob).digest('base64').replace(/=+$/, '')
  assert.equal(hostKeyFingerprint(line), want)

  // The failure this pins is a real one: the algorithm sits in the same line
  // and hashing it produces a plausible-looking identifier no host has.
  const algorithm = Buffer.from('ssh-ed25519')
  const wrong =
    'SHA256:' + createHash('sha256').update(algorithm).digest('base64').replace(/=+$/, '')
  assert.notEqual(hostKeyFingerprint(line), wrong)
})

test('setting a host to raw writes the method against the host key', async () => {
  const { page, calls } = recordingPage()
  await recordHostMethod(page as never, { port: 4711, token: 'tok' }, 'SHA256:abc', 'raw')
  assert.deepEqual(calls, [
    {
      method: 'connections.setIntegrationMethod',
      params: { fingerprint: 'SHA256:abc', method: 'raw' },
    },
  ])
})

test('startSshd stops the child and removes announced artifacts when READY times out', async (t) => {
  let childArmed: Promise<void> | null = null
  const { root } = makeFakeSshd(
    t,
    `
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'
const base = process.env.HOME
const portsDir = path.join(base, 'ports-tools')
const cueFile = path.join(base, 'host-key-cue')
mkdirSync(portsDir, { recursive: true })
writeFileSync(cueFile, 'cue')
writeFileSync(path.join(base, 'pid'), String(process.pid))
process.on('SIGTERM', () => {
  writeFileSync(path.join(base, 'sigterm'), 'yes')
  process.exit(0)
})
process.stdout.write('PORTSTOOLS=' + portsDir + '\\n')
process.stdout.write('HOSTKEYCUE=' + cueFile + '\\n')
process.stdout.write('CHILD_ARMED\\n')
setInterval(() => {}, 1000)
`,
    (proc) => {
      childArmed = waitForChildMarker(proc, 'CHILD_ARMED\n')
    },
  )
  const { result: startPromise, arm } = withDeferredReadyTimeout(t, 150, () =>
    startSshd({ home: root, cwd: root, readyTimeoutMs: 150 }),
  )
  assert.ok(childArmed !== null)
  await childArmed
  arm()
  await assert.rejects(() => startPromise, /e2e-sshd did not print READY/)
  const pid = Number(readFileSync(path.join(root, 'pid'), 'utf8'))
  assert.equal(readFileSync(path.join(root, 'sigterm'), 'utf8'), 'yes')
  assert.equal(isAlive(pid), false)
  assert.equal(existsSync(path.join(root, 'ports-tools')), false)
  assert.equal(existsSync(path.join(root, 'host-key-cue')), false)
})

test('startSshd drains buffered artifacts on shutdown and ignores a late READY', async (t) => {
  let childArmed: Promise<void> | null = null
  const { root } = makeFakeSshd(
    t,
    `
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'
const base = process.env.HOME
const portsDir = path.join(base, 'ports-tools')
const cueFile = path.join(base, 'host-key-cue')
mkdirSync(portsDir, { recursive: true })
writeFileSync(cueFile, 'cue')
process.on('SIGTERM', () => {
  process.stdout.write(
    [
      'PORTSTOOLS=' + portsDir,
      'HOSTKEYCUE=' + cueFile,
      'ADDR=127.0.0.1:2222',
      'USERKEY=/tmp/key',
      'KNOWNHOSTS=known',
      'READY',
      '',
    ].join('\\n'),
    () => process.exit(0),
  )
})
process.stdout.write('CHILD_ARMED\\n')
setInterval(() => {}, 1000)
`,
    (proc) => {
      childArmed = waitForChildMarker(proc, 'CHILD_ARMED\n')
    },
  )
  const { result: startPromise, arm } = withDeferredReadyTimeout(t, 150, () =>
    startSshd({ home: root, cwd: root, readyTimeoutMs: 150 }),
  )
  assert.ok(childArmed !== null)
  await childArmed
  arm()
  await assert.rejects(() => startPromise, /e2e-sshd did not print READY/)
  assert.equal(existsSync(path.join(root, 'ports-tools')), false)
  assert.equal(existsSync(path.join(root, 'host-key-cue')), false)
})

test('startSshd removes the parent ports-tools root even when PORTSTOOLS= was never printed', async (t) => {
  let childArmed: Promise<void> | null = null
  let portsToolsRoot = ''
  const { root } = makeFakeSshd(
    t,
    `
import { mkdirSync } from 'node:fs'
import path from 'node:path'
const flagIndex = process.argv.indexOf('-ports-tools-root')
const portsRoot = process.argv[flagIndex + 1]
mkdirSync(path.join(portsRoot, 'unannounced'), { recursive: true })
process.on('SIGTERM', () => process.exit(0))
process.stdout.write('CHILD_ARMED\\n')
setInterval(() => {}, 1000)
`,
    (proc, argv) => {
      const flagIndex = argv.indexOf('-ports-tools-root')
      assert.ok(flagIndex >= 0, 'startSshd must pass -ports-tools-root')
      portsToolsRoot = argv[flagIndex + 1] ?? ''
      assert.ok(portsToolsRoot !== '' && existsSync(portsToolsRoot))
      childArmed = waitForChildMarker(proc, 'CHILD_ARMED\n')
    },
  )
  const { result: startPromise, arm } = withDeferredReadyTimeout(t, 150, () =>
    startSshd({ home: root, cwd: root, portsTools: 'fake', readyTimeoutMs: 150 }),
  )
  assert.ok(childArmed !== null)
  await childArmed
  assert.equal(existsSync(path.join(portsToolsRoot, 'unannounced')), true)
  arm()
  await assert.rejects(() => startPromise, /e2e-sshd did not print READY/)
  assert.equal(existsSync(portsToolsRoot), false)
})

test('startSshd removes announced artifacts when the child exits before READY', async (t) => {
  const { root } = makeFakeSshd(
    t,
    `
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'
const base = process.env.HOME
const portsDir = path.join(base, 'ports-tools')
const cueFile = path.join(base, 'host-key-cue')
mkdirSync(portsDir, { recursive: true })
writeFileSync(cueFile, 'cue')
process.stdout.write('PORTSTOOLS=' + portsDir + '\\n')
process.stdout.write('HOSTKEYCUE=' + cueFile + '\\n')
process.exit(7)
`,
  )
  await assert.rejects(
    () => startSshd({ home: root, cwd: root, readyTimeoutMs: 5_000 }),
    /e2e-sshd exited early \(7\)/,
  )
  assert.equal(existsSync(path.join(root, 'ports-tools')), false)
  assert.equal(existsSync(path.join(root, 'host-key-cue')), false)
})

test('startSshd rejects cleanly when the binary fails to spawn', async (t) => {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-sshd-unit-missing-'))
  t.after(() => realRmSync(root, { recursive: true, force: true }))
  currentStand = { sshd: path.join(root, 'does-not-exist') }
  await assert.rejects(
    () => startSshd({ home: root, cwd: root, readyTimeoutMs: 5_000 }),
    /e2e-sshd failed to start/,
  )
})

test('startSshd transfers artifact ownership on READY and stopSshd cleans up both', async (t) => {
  const { root } = makeFakeSshd(
    t,
    `
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'
const base = process.env.HOME
const portsDir = path.join(base, 'ports-tools')
const cueFile = path.join(base, 'host-key-cue')
mkdirSync(portsDir, { recursive: true })
writeFileSync(cueFile, 'cue')
process.on('SIGTERM', () => process.exit(0))
process.stdout.write(
  [
    'ADDR=127.0.0.1:2222',
    'USERKEY=/tmp/key',
    'KNOWNHOSTS=known',
    'PORTSTOOLS=' + portsDir,
    'HOSTKEYCUE=' + cueFile,
    'READY',
    '',
  ].join('\\n'),
)
setInterval(() => {}, 1000)
`,
  )
  const fixture = await startSshd({ home: root, cwd: root, readyTimeoutMs: 5_000 })
  assert.equal(existsSync(fixture.portsTools), true)
  assert.equal(existsSync(fixture.hostKeyCue), true)
  await stopSshd(fixture)
  assert.equal(isAlive(fixture.proc.pid), false)
  assert.equal(existsSync(fixture.portsTools), false)
  assert.equal(existsSync(fixture.hostKeyCue), false)
})

test('stopSshd still removes hostKeyCue when removing portsTools fails', async (t) => {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-sshd-unit-stop-'))
  t.after(() => {
    rmSyncHook = null
    realRmSync(root, { recursive: true, force: true })
  })
  const portsDir = path.join(root, 'ports-tools')
  const cueFile = path.join(root, 'host-key-cue')
  writeFileSync(cueFile, 'cue')
  const portsErr = Object.assign(new Error('ENOTEMPTY: ports-tools'), { code: 'ENOTEMPTY' })
  rmSyncHook = (target, options) => {
    if (String(target) === portsDir) throw portsErr
    realRmSync(target, options)
  }
  await assert.rejects(
    () =>
      stopSshd({
        proc: { pid: 1, exitCode: 0, signalCode: null },
        portsTools: portsDir,
        hostKeyCue: cueFile,
      }),
    (error) => error === portsErr,
  )
  assert.equal(existsSync(cueFile), false)
})

test('cleanupAfterFailedStart cleans both dirs independently and preserves the startup error', async (t) => {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-sshd-unit-cleanup-'))
  t.after(() => {
    rmSyncHook = null
    realRmSync(root, { recursive: true, force: true })
  })
  const remoteHome = path.join(root, 'remote-home')
  const killDir = path.join(root, 'kill-dir')
  writeFileSync(remoteHome, 'busy')
  writeFileSync(killDir, 'kill')
  const startupError = new Error('forced startup failure')
  const cleanupError = Object.assign(new Error('ENOTEMPTY: remote-home'), { code: 'ENOTEMPTY' })
  const attempted: string[] = []
  rmSyncHook = (target, options) => {
    attempted.push(String(target))
    if (String(target) === remoteHome) throw cleanupError
    realRmSync(target, options)
  }
  await assert.rejects(
    () =>
      cleanupAfterFailedStart(
        async () => {
          throw startupError
        },
        () => [remoteHome, killDir],
      ),
    (error) => error === startupError,
  )
  assert.deepEqual(attempted, [remoteHome, killDir])
  assert.equal(existsSync(remoteHome), true)
  assert.equal(existsSync(killDir), false)

  const value = await cleanupAfterFailedStart(
    async () => 'ok',
    () => [remoteHome],
  )
  assert.equal(value, 'ok')
  assert.equal(existsSync(remoteHome), true)
})

test('removeDirsIndependently attempts every directory and rethrows the first error', (t) => {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-sshd-unit-remove-'))
  t.after(() => {
    rmSyncHook = null
    realRmSync(root, { recursive: true, force: true })
  })
  const first = path.join(root, 'first')
  const second = path.join(root, 'second')
  writeFileSync(first, '1')
  writeFileSync(second, '2')
  const firstErr = new Error('first failed')
  rmSyncHook = (target, options) => {
    if (String(target) === first) throw firstErr
    realRmSync(target, options)
  }
  assert.throws(
    () => removeDirsIndependently([first, null, second]),
    (error) => error === firstErr,
  )
  assert.equal(existsSync(first), true)
  assert.equal(existsSync(second), false)
})
