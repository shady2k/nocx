import { spawn, type ChildProcess, type SpawnOptions } from 'node:child_process'
import { existsSync, readdirSync, readFileSync } from 'node:fs'

export const HELPER_CRASH_HEADER = /^nocx-helper crash pid=(\d+) generation=[^\n]+\n/

/** The `nocx-helper serve` processes whose HOME is `home`, read off /proc. */
export function helperDaemons(home: string): Array<{ pid: number; binary: string }> {
  let entries: string[]
  try {
    entries = readdirSync('/proc')
  } catch {
    return []
  }
  const daemons: Array<{ pid: number; binary: string }> = []
  for (const entry of entries) {
    if (!/^\d+$/.test(entry)) continue
    try {
      const argv = readFileSync(`/proc/${entry}/cmdline`, 'utf8').split('\0').filter(Boolean)
      if (argv.length !== 2 || argv[1] !== 'serve' || !argv[0].endsWith('nocx-helper')) continue
      const env = readFileSync(`/proc/${entry}/environ`, 'utf8').split('\0')
      if (env.includes(`HOME=${home}`)) daemons.push({ pid: Number(entry), binary: argv[0] })
    } catch {
      /* gone, or not ours to read */
    }
  }
  return daemons
}

export function helperDaemonPids(home: string): number[] {
  return helperDaemons(home).map((d) => d.pid)
}

export interface HelperDumpDeps {
  findDaemons?: (home: string) => Array<{ pid: number; binary: string }>
  signalProcess?: (pid: number, signal: NodeJS.Signals) => void
  spawnRecovery?: (binary: string, args: string[], options: SpawnOptions) => ChildProcess
  deadlineMs?: number
  sigtermGraceMs?: number
  sigkillGraceMs?: number
  pollIntervalMs?: number
}

/**
 * SIGQUIT the helper daemon serving this backend's home and keep its stacks.
 * Find the daemon by its HOME and `serve` argument in /proc, wait for it to
 * exit so its crash staging lock is released, then start `serve` briefly so
 * startup recovery publishes `helper.crash.log` atomically (ADR-ggf1321h).
 */
export async function captureHelperGoroutineDump(
  home: string | undefined,
  log: string | undefined,
  deps: HelperDumpDeps = {},
): Promise<string> {
  if (!home || !log) {
    return 'not captured: the backend was never started'
  }
  const findDaemons = deps.findDaemons ?? helperDaemons
  const signalProcess = deps.signalProcess ?? ((pid, sig) => process.kill(pid, sig))
  const spawnRecovery = deps.spawnRecovery ?? spawn
  const deadlineMs = deps.deadlineMs ?? 5_000
  const sigtermGraceMs = deps.sigtermGraceMs ?? 1_000
  const sigkillGraceMs = deps.sigkillGraceMs ?? 500
  const pollIntervalMs = deps.pollIntervalMs ?? 25

  const daemons = findDaemons(home)
  if (daemons.length === 0) {
    return 'not captured: no helper daemon serves this home'
  }
  const pids = daemons.map((d) => d.pid)
  let recovery: ChildProcess | null = null
  let spawnError: Error | null = null
  let recoveryExited = false
  try {
    const previous = existsSync(log) ? readFileSync(log, 'utf8') : ''
    for (const pid of pids) signalProcess(pid, 'SIGQUIT')
    const deadline = Date.now() + deadlineMs
    while (
      Date.now() < deadline &&
      findDaemons(home)
        .map((d) => d.pid)
        .some((p) => pids.includes(p))
    ) {
      await new Promise((r) => setTimeout(r, pollIntervalMs))
    }
    if (
      findDaemons(home)
        .map((d) => d.pid)
        .some((p) => pids.includes(p))
    ) {
      return `not captured: helper daemon (${pids.join(', ')}) did not exit after SIGQUIT within 5 s`
    }
    recovery = spawnRecovery(daemons[0].binary, ['serve'], {
      env: { ...process.env, HOME: home },
      stdio: 'ignore',
    })
    const proc = recovery
    // Attach error/exit listeners synchronously so an asynchronous spawn failure
    // (such as ENOENT if the binary vanished) cannot emit an unhandled error
    // and abort diagnostic collection for the backend.
    proc.on('error', (err) => {
      spawnError = err
      recoveryExited = true
    })
    proc.once('exit', () => {
      recoveryExited = true
    })
    proc.once('close', () => {
      recoveryExited = true
    })

    const readNewReport = (): string | null => {
      const report = existsSync(log) ? readFileSync(log, 'utf8') : ''
      const pid = Number(HELPER_CRASH_HEADER.exec(report)?.[1])
      if (report !== previous && pids.includes(pid) && report.includes('\nSIGQUIT: quit')) {
        return report
      }
      return null
    }

    while (Date.now() < deadline) {
      const report = readNewReport()
      if (report !== null) {
        return report
      }
      if (spawnError) {
        return `not captured: ${String(spawnError)}`
      }
      if (recoveryExited) {
        const finalReport = readNewReport()
        if (finalReport !== null) {
          return finalReport
        }
        return `not captured: helper recovery process exited before writing a new SIGQUIT report to ${log}`
      }
      await new Promise((r) => setTimeout(r, pollIntervalMs))
    }
    return `not captured: no new SIGQUIT report from an exited helper (expected pid ${pids.join(', ')}) in ${log} within 5 s`
  } catch (error) {
    return `not captured: ${String(error)}`
  } finally {
    if (
      recovery &&
      !spawnError &&
      !recoveryExited &&
      recovery.pid !== undefined &&
      recovery.exitCode === null &&
      recovery.signalCode === null
    ) {
      const proc = recovery
      await new Promise<void>((resolveExit) => {
        let killTimer: NodeJS.Timeout | undefined
        const finish = () => {
          clearTimeout(timer)
          if (killTimer) clearTimeout(killTimer)
          proc.off('exit', finish)
          proc.off('close', finish)
          resolveExit()
        }
        const timer = setTimeout(() => {
          try {
            proc.kill('SIGKILL')
          } catch {
            /* already gone */
          }
          killTimer = setTimeout(finish, sigkillGraceMs)
        }, sigtermGraceMs)
        proc.once('exit', finish)
        proc.once('close', finish)
        try {
          if (!proc.kill('SIGTERM')) {
            finish()
          }
        } catch {
          finish()
        }
      })
    }
  }
}

export async function captureBackendGoroutineDump(
  proc: ChildProcess | null,
  logPath: string,
  timeoutMs = 5_000,
): Promise<{ goroutineDump: string; goroutineDumpOffset: number | undefined }> {
  if (!proc || proc.exitCode !== null) {
    return {
      goroutineDump: 'not captured: backend was already stopped',
      goroutineDumpOffset: undefined,
    }
  }
  let exitTimer: NodeJS.Timeout | undefined
  const exited = new Promise<boolean>((resolveExit) => {
    if (proc.exitCode !== null) {
      resolveExit(true)
      return
    }
    proc.once('close', () => {
      if (exitTimer) clearTimeout(exitTimer)
      resolveExit(true)
    })
    // Do not let a failed diagnostic hang the test after its assertion failed.
    exitTimer = setTimeout(() => resolveExit(false), timeoutMs)
  })
  try {
    const dumpSearchFrom = readFileSync(logPath, 'utf8').length
    if (!proc.kill('SIGQUIT')) {
      if (exitTimer) clearTimeout(exitTimer)
      return {
        goroutineDump: 'not captured: SIGQUIT could not be sent to the backend',
        goroutineDumpOffset: undefined,
      }
    }
    if (!(await exited)) {
      return {
        goroutineDump: 'not captured: backend did not exit after SIGQUIT within 5 s',
        goroutineDumpOffset: undefined,
      }
    }
    const log = readFileSync(logPath, 'utf8')
    const marker = 'SIGQUIT: quit'
    const start = log.indexOf(marker, dumpSearchFrom)
    if (start < 0) {
      return {
        goroutineDump:
          'not captured: backend exited after SIGQUIT without a Go goroutine dump marker',
        goroutineDumpOffset: undefined,
      }
    }
    return {
      goroutineDump: log.slice(start).trimEnd(),
      goroutineDumpOffset: start,
    }
  } catch (error) {
    if (exitTimer) clearTimeout(exitTimer)
    return {
      goroutineDump: `not captured: ${String(error)}`,
      goroutineDumpOffset: undefined,
    }
  }
}

export async function captureDiagnosticsDumps(options: {
  home: string | undefined
  helperCrashLogFile: string | undefined
  backendProc: ChildProcess | null
  backendLogPath: string
  helperDeps?: HelperDumpDeps
  backendTimeoutMs?: number
}): Promise<{
  helperGoroutineDump: string
  goroutineDump: string
  goroutineDumpOffset: number | undefined
}> {
  // The helper first: the backend's stacks can only show it waiting on the
  // helper, and the helper's say what it is waiting on in turn.
  const helperGoroutineDump = await captureHelperGoroutineDump(
    options.home,
    options.helperCrashLogFile,
    options.helperDeps,
  )
  const { goroutineDump, goroutineDumpOffset } = await captureBackendGoroutineDump(
    options.backendProc,
    options.backendLogPath,
    options.backendTimeoutMs,
  )
  return { helperGoroutineDump, goroutineDump, goroutineDumpOffset }
}
