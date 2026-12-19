import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawn, type ChildProcess } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

import { captureDiagnosticsDumps, captureHelperGoroutineDump } from './helper-dump.mts'

test('missing helper binary emits ENOENT without aborting backend goroutine dump', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'nocx-helper-dump-enoent-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const home = join(dir, 'home')
  const helperCrashLogFile = join(home, 'helper.crash.log')
  const backendLogPath = join(dir, 'backend.log')
  writeFileSync(backendLogPath, 'initial backend log line\n')

  // Real backend-like child that emits a SIGQUIT stack marker and exits.
  const backendProc = spawn(
    process.execPath,
    [
      '-e',
      `const fs = require('node:fs');
      process.on('SIGQUIT', () => {
        fs.appendFileSync(process.argv[1], 'SIGQUIT: quit\\ngoroutine 1 [running]:\\n');
        process.exit(2);
      });
      setInterval(() => {}, 1000);
      console.log('ready');`,
      backendLogPath,
    ],
    { stdio: ['ignore', 'pipe', 'ignore'] },
  )
  t.after(() => {
    if (backendProc.exitCode === null && backendProc.signalCode === null) {
      backendProc.kill('SIGKILL')
    }
  })

  await new Promise<void>((resolveReady, rejectReady) => {
    backendProc.once('error', rejectReady)
    backendProc.stdout?.once('data', () => resolveReady())
  })

  let daemonAlive = true
  const missingBinary = join(dir, 'deleted-nocx-helper')
  const startedAt = Date.now()
  const dumps = await captureDiagnosticsDumps({
    home,
    helperCrashLogFile,
    backendProc,
    backendLogPath,
    helperDeps: {
      findDaemons: () => (daemonAlive ? [{ pid: 999999, binary: missingBinary }] : []),
      signalProcess: () => {
        daemonAlive = false
      },
      deadlineMs: 2_000,
      sigtermGraceMs: 200,
      sigkillGraceMs: 200,
      pollIntervalMs: 10,
    },
    backendTimeoutMs: 2_000,
  })
  const elapsedMs = Date.now() - startedAt

  assert.match(dumps.helperGoroutineDump, /^not captured: .*ENOENT/)
  assert.ok(elapsedMs < 1_500, `ENOENT spawn stalled diagnostics for ${elapsedMs} ms`)
  assert.match(dumps.goroutineDump, /^SIGQUIT: quit\ngoroutine 1 \[running\]:$/)
  assert.equal(dumps.goroutineDumpOffset, 'initial backend log line\n'.length)
})

test('recovery child ignoring SIGTERM is terminated via SIGKILL after grace timeout', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'nocx-helper-dump-sigkill-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const home = join(dir, 'home')
  const helperCrashLogFile = join(home, 'helper.crash.log')
  let daemonAlive = true
  let spawned: ChildProcess | null = null
  t.after(() => {
    if (spawned && spawned.exitCode === null && spawned.signalCode === null) {
      spawned.kill('SIGKILL')
    }
  })

  const out = await captureHelperGoroutineDump(home, helperCrashLogFile, {
    findDaemons: () => (daemonAlive ? [{ pid: 888888, binary: 'ignored' }] : []),
    signalProcess: () => {
      daemonAlive = false
    },
    spawnRecovery: () => {
      spawned = spawn(
        process.execPath,
        ['-e', "process.on('SIGTERM', () => {}); setInterval(() => {}, 1000);"],
        { stdio: 'ignore' },
      )
      return spawned
    },
    deadlineMs: 100,
    sigtermGraceMs: 100,
    sigkillGraceMs: 500,
    pollIntervalMs: 10,
  })

  assert.match(out, /^not captured:/)
  assert.ok(spawned, 'expected recovery child to be spawned')
  assert.equal(
    (spawned as ChildProcess).signalCode,
    'SIGKILL',
    'expected stubborn recovery child to be killed with SIGKILL',
  )
})

test('captureHelperGoroutineDump returns newly published SIGQUIT report and stops recovery child', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'nocx-helper-dump-ok-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const home = join(dir, 'home')
  mkdirSync(home, { recursive: true })
  const helperCrashLogFile = join(home, 'helper.crash.log')
  let daemonAlive = true
  let spawned: ChildProcess | null = null
  t.after(() => {
    if (spawned && spawned.exitCode === null && spawned.signalCode === null) {
      spawned.kill('SIGKILL')
    }
  })

  const wantReport =
    'nocx-helper crash pid=777777 generation=gen-ok\nSIGQUIT: quit\ngoroutine 1 [running]:\n'
  const out = await captureHelperGoroutineDump(home, helperCrashLogFile, {
    findDaemons: () => (daemonAlive ? [{ pid: 777777, binary: 'ignored' }] : []),
    signalProcess: () => {
      daemonAlive = false
    },
    spawnRecovery: () => {
      spawned = spawn(
        process.execPath,
        [
          '-e',
          `const fs = require('node:fs');
          fs.writeFileSync(process.argv[1], process.argv[2]);
          setInterval(() => {}, 1000);`,
          helperCrashLogFile,
          wantReport,
        ],
        { stdio: 'ignore' },
      )
      return spawned
    },
    deadlineMs: 2_000,
    sigtermGraceMs: 500,
    sigkillGraceMs: 500,
    pollIntervalMs: 10,
  })

  assert.equal(out, wantReport)
  assert.ok(spawned, 'expected recovery child to be spawned')
  assert.equal((spawned as ChildProcess).signalCode, 'SIGTERM')
})
