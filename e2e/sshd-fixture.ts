// The in-process SSH fixture, as a module rather than a fourth private copy.
//
// `cmd/e2e-sshd` is a REAL sshd: it authenticates, runs `bash` on a real PTY,
// serves the SFTP subsystem from the real filesystem — which is what makes it
// usable as the far side of an upload, the bytes nocx sends land in a
// directory this process can read back — and forwards TCP in both directions,
// so a request routed through a connection actually crosses it.
//
// Three specs already start it and each spells the same handshake out again
// (connection-password.spec.ts:112, shell-mode.spec.ts:32,
// nocxify-journey.spec.ts:84). None of the three EXPORTS its helper, so there
// was no existing answer to extend from a fourth spec; this file is where that
// answer can live, and consolidating the three onto it is a change to files
// this task does not own — recorded rather than done here.
//
// ## Two things this helper decides that the private copies do not
//
// **The remote HOME.** The local backend installs `~/.nocx` and its shell rc
// hooks into its own HOME on every start, so an sshd that shares that HOME
// spawns a shell that sources them and the connection comes up integrated by
// accident (shell-mode.spec.ts:44 pays for this). A caller states the remote
// home; nothing is inherited.
//
// **The remote CWD.** `startCommand` sets no `cmd.Dir`, so the shell inherits
// the SERVER PROCESS's working directory — which, spawned from Playwright, is
// the repo root. A tab's cwd is where a dropped file goes, so leaving that to
// inheritance means uploading into the checkout. The caller states it.
import { spawn, type ChildProcess } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import {
  existsSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { createConnection } from 'node:net'
import { tmpdir } from 'node:os'
import path from 'node:path'

import type { Page } from '@playwright/test'
import { readStand } from './stand'

export interface SshdFixture {
  proc: ChildProcess
  /** The host the server bound, from its own ADDR line. */
  host: string
  port: number
  /** Private key file for the user the fixture accepts. */
  userKey: string
  /** Synthetic account identifier; never copied from the invoking account. */
  user: string
  /**
   * The RSA user key the fixture minted and also accepts, when it was started
   * with `-rsa-key`, in the OpenSSH encoding.
   *
   * It exists for the credential shape whose public key TYPE is not the
   * algorithm a modern server negotiates (`ssh-rsa` is SHA-1, excluded from
   * `PubkeyAcceptedAlgorithms` since OpenSSH 8.8): a spec stores this path's
   * bytes in the vault and opens a pane with it (nocx-1ebrs.17).
   */
  rsaKey?: string
  /** A known_hosts line for the host key this spawn minted. */
  knownHosts: string
  /**
   * The gate this fixture watches for a kill cue: writing a new string there
   * SIGKILLs the helper daemon installed under its account, with the SSH
   * transport untouched, and the fixture answers each cue with
   * `HELPERKILLED=<pid> cue=<cue>` per process signalled and a final
   * `HELPERKILLDONE=<n> cue=<cue>`.
   *
   * Empty unless the caller started the fixture with `-helper-kill-dir <dir>`
   * (an entry in `args`): a run that kills nothing watches nothing. The
   * directory belongs to the caller — the cue file is `<dir>/cue`, and the
   * caller removes the directory.
   *
   * It is `killFarHelper`'s business in `far-helper-faults.ts`, which is where
   * the protocol is stated and where a spec should look; this field is only the
   * path the far side announced.
   */
  helperKillFile: string
  /**
   * The gate this fixture watches for a host-key rotation, when it was started
   * with `-host-key-cue <dir>`: writing a new nonce to this path makes the NEXT
   * connection present a different host key, while `knownHosts` keeps naming the
   * original one. Empty when the switch is off.
   *
   * It exists for Q8/C3: the criterion is a count at the SERVER (zero
   * signatures after the change), so the server is the one who must change.
   * `rotateHostKey` is the protocol; this field is only the path the far side
   * announced.
   */
  hostKeyCue: string
  /**
   * The directory of port-probe fixtures this run put in FRONT of the
   * session's PATH, or '' when it did not.
   *
   * `cmd/e2e-sshd -ports-tools` (portstools.go) makes the host's port tool a
   * fact a spec chooses: `fake` prints one fixed listener, `absent` makes
   * ss/netstat/lsof/sockstat exit 127 with "not found" — a host with no tool
   * at all (design §5.10 scenario 8, nocx-oalo1.13.4). Every script appends to
   * `calls` in this directory, so `portsExecs()` is the fixture's own account
   * of whether the ladder ran: a raw host must leave it empty, which is not
   * something this side of the wire can otherwise observe.
   */
  portsTools: string
  /** Parent temp root created before spawn when portsTools is enabled. */
  portsToolsRoot?: string
  /**
   * Every machine-readable line the server has printed so far, in arrival
   * order — the handshake lines above and everything after READY.
   *
   * It exists for `TCPIP=<host:port>`, which the server prints once it has
   * connected the far end of a `direct-tcpip` channel. A spec routing an HTTP
   * request through this fixture polls for that line: when both endpoints sit
   * on this machine's loopback, a request that went through the connection and
   * one that went around it look identical at the destination, so the server's
   * own account is the only thing that tells them apart.
   *
   * A live array, not a snapshot: it keeps filling as the server prints, so a
   * caller polls it rather than waiting a while and reading once.
   */
  lines(): readonly string[]
}

/**
 * How long a fixture gets to end its own sessions before it is killed.
 *
 * The fixture's own bounds are two five-second waits (cmd/e2e-sshd/
 * shutdown.go), so this is the outer guard that keeps a hung fixture from
 * hanging a spec — not the wait a healthy shutdown takes, which ends on the
 * process's exit event.
 */
const SHUTDOWN_GRACE_MS = 15_000

export interface StartSshdOptions {
  /** HOME (and the XDG roots under it) for the shells this server spawns. */
  home: string
  /** Working directory for the server, and therefore for the shells it
   *  spawns — the cwd a connected tab reports over OSC 7. */
  cwd: string
  /**
   * The host's port tool, as this run decides it: `fake` is an `ss` that
   * prints one fixed listener, `absent` is every rung exiting 127 with
   * "not found". Absent means the fixture puts nothing in front of PATH, and
   * the host's own tools are whatever the machine has.
   */
  portsTools?: 'fake' | 'absent'
  /** Host fixture tools that take priority over the machine's PATH. */
  pathPrefix?: string
  /** Extra flags, e.g. `['-password', 'secret']`. */
  args?: string[]
  /** Override the default 30 s wait for READY (used by unit tests). */
  readyTimeoutMs?: number
}

/**
 * Every invocation of the port-probe fixtures, one per line, or [] when none
 * ran — which is the statement a raw-host case asserts ("no ports exec").
 *
 * An empty answer is only evidence when the directory is not: a case that
 * asserts "the ladder never ran" must first require a NON-empty
 * `fixture.portsTools`, or a run where the switch never reached the server
 * would satisfy it with nothing raised to run the ladder.
 */
export function portsExecs(fixture: SshdFixture): string[] {
  if (fixture.portsTools === '') return []
  const file = path.join(fixture.portsTools, 'calls')
  if (!existsSync(file)) return []
  return readFileSync(file, 'utf8')
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '')
}

/**
 * End a fixture, and remove what it made.
 *
 * ASKED, NOT KILLED, AND WAITED FOR (nocx-y5jx1.1, ALX-3525). The fixture's
 * shells and execs are sessions of their own, so the SIGKILL this used to send
 * ended `e2e-sshd` and left them running under the account home; an
 * interactive bash writes `~/.bash_history` as the closed pty hangs it up, and
 * a caller that removed the home on the exit event got `ENOTEMPTY` from a
 * removal racing a live writer (CI run 48604641713).
 *
 * So SIGTERM first: the fixture hangs up every session it started and exits
 * only after each is reaped (cmd/e2e-sshd/shutdown.go), which makes this
 * function's own return the fact a caller needs — nothing it started is still
 * writing when the fixture's directories, or the account home beside them, are
 * removed. A fixture that does not answer is killed after the grace, because a
 * shutdown that waits forever is worse than a leftover directory.
 *
 * THE PORT-TOOL DIRECTORY IS REMOVED HERE, not only by the server's own
 * `defer`. Specifications end this fixture with a signal — SIGKILL in most of
 * them — and a process killed by a signal runs no deferred function, so the
 * directory `-ports-tools` created lived on under TMPDIR forever, one per run
 * since the switch was added (nocx-oalo1.13.4 review, ALX-1865 item 7). The
 * server's defer still covers an orderly exit; this covers the teardown a spec
 * actually performs, and both are idempotent.
 */
export interface CleanupOptions {
  maxRetries?: number
  retryDelay?: number
}

/** Remove directories independently, throwing the first error encountered. */
export function removeDirsIndependently(
  dirs: readonly (string | null | undefined)[],
  opts: CleanupOptions = {},
): void {
  let firstError: unknown
  let failed = false
  for (const dir of dirs) {
    if (!dir) continue
    try {
      rmSync(dir, {
        recursive: true,
        force: true,
        ...(opts.maxRetries === undefined ? {} : { maxRetries: opts.maxRetries }),
        ...(opts.retryDelay === undefined ? {} : { retryDelay: opts.retryDelay }),
      })
    } catch (error) {
      if (!failed) {
        firstError = error
        failed = true
      }
    }
  }
  if (failed) throw firstError
}

/** Run startup logic and, if it fails, remove every allocated directory
 *  independently without letting a cleanup failure mask the startup error. */
export async function cleanupAfterFailedStart<T>(
  fn: () => Promise<T>,
  dirs: () => readonly (string | null | undefined)[],
): Promise<T> {
  try {
    return await fn()
  } catch (error) {
    try {
      removeDirsIndependently(dirs(), { maxRetries: 20, retryDelay: 100 })
    } catch {
      // Preserve the original startup failure; every removal was attempted independently.
    }
    throw error
  }
}

async function stopProcess(proc: ChildProcess): Promise<void> {
  if (proc.pid === undefined || proc.exitCode !== null || proc.signalCode !== null) return
  const exited = new Promise<void>((resolve) => {
    if (proc.exitCode !== null || proc.signalCode !== null) resolve()
    else proc.once('exit', () => resolve())
  })
  const hard = setTimeout(() => {
    if (proc.exitCode === null && proc.signalCode === null) proc.kill('SIGKILL')
  }, SHUTDOWN_GRACE_MS)
  hard.unref?.()
  try {
    proc.kill('SIGTERM')
    await exited
  } finally {
    clearTimeout(hard)
  }
}

function removeFixtureArtifacts(portsTools: string, hostKeyCue: string, portsToolsRoot = ''): void {
  let firstError: unknown
  let failed = false
  const attempt = (fn: () => void): void => {
    try {
      fn()
    } catch (error) {
      if (!failed) {
        firstError = error
        failed = true
      }
    }
  }
  if (portsTools !== '') attempt(() => rmSync(portsTools, { recursive: true, force: true }))
  // Only delete the fixture's own cue file; the caller owns the parent directory.
  if (hostKeyCue !== '') attempt(() => rmSync(hostKeyCue, { force: true }))
  if (portsToolsRoot !== '') attempt(() => rmSync(portsToolsRoot, { recursive: true, force: true }))
  if (failed) throw firstError
}

export async function stopSshd(fixture: SshdFixture): Promise<void> {
  let firstError: unknown
  let failed = false
  try {
    await stopProcess(fixture.proc)
  } catch (error) {
    firstError = error
    failed = true
  }
  try {
    removeFixtureArtifacts(fixture.portsTools, fixture.hostKeyCue, fixture.portsToolsRoot)
  } catch (error) {
    if (!failed) {
      firstError = error
      failed = true
    }
  }
  if (failed) throw firstError
}

/**
 * The fixture's SFTP link, shaped on purpose.
 *
 * A helper install is 15.3 MB and over loopback it is over before a spec can
 * look at it. The stand's SFTP server reads uploads at `bytesPerSecond` while
 * `until` does not exist, and goes to full speed the moment the spec creates
 * that file — so "the install takes as long as this assertion needs" is a
 * fixture state and not a sleep, and the same spec can then watch the same
 * install finish (nocx-3an1s.2.10).
 */
export interface SlowSftp {
  /** Path that must not exist for the pacing to apply. */
  until: string
  /** Upload (client to server) rate in bytes per second. */
  bytesPerSecond: number
}

/** The argv that shapes the fixture's SFTP link, or none. */
function sftpArgs(slow: SlowSftp | undefined): string[] {
  if (slow === undefined) return []
  return ['-sftp-slow-until', slow.until, '-sftp-upload-bps', String(slow.bytesPerSecond)]
}

/** Allocate a short isolated remote HOME under canonical /tmp so helper tool
 *  sockets stay within the 103-byte Unix socket path bound on Linux and macOS. */
export function createShortRemoteHome(): string {
  return mkdtempSync(path.join(realpathSync.native('/tmp'), 'ncx-r-'))
}

/** Spawn the fixture built in global setup and resolve when it is ready. */
export function startSshd(opts: StartSshdOptions & { slowSftp?: SlowSftp }): Promise<SshdFixture> {
  // Allocate the parent directory for -ports-tools before spawn so timeout or
  // SIGTERM between os.MkdirTemp and PORTSTOOLS= cannot orphan it in TMPDIR.
  const portsToolsRoot =
    opts.portsTools === undefined ? '' : mkdtempSync(path.join(tmpdir(), 'nocx-e2e-ports-tools-'))
  let proc: ChildProcess
  try {
    proc = spawn(
      readStand().sshd,
      [
        ...(opts.args ?? []),
        ...(opts.portsTools === undefined
          ? []
          : ['-ports-tools', opts.portsTools, '-ports-tools-root', portsToolsRoot]),
        ...sftpArgs(opts.slowSftp),
      ],
      {
        stdio: ['ignore', 'pipe', 'inherit'],
        cwd: opts.cwd,
        env: {
          ...process.env,
          ...(opts.pathPrefix === undefined
            ? {}
            : { PATH: [opts.pathPrefix, process.env.PATH].join(path.delimiter) }),
          HOME: opts.home,
          ZDOTDIR: opts.home,
          XDG_CONFIG_HOME: path.join(opts.home, '.config'),
          XDG_DATA_HOME: path.join(opts.home, '.local', 'share'),
          XDG_CACHE_HOME: path.join(opts.home, '.cache'),
        },
      },
    )
  } catch (error) {
    if (portsToolsRoot !== '') {
      try {
        rmSync(portsToolsRoot, { recursive: true, force: true })
      } catch {
        // Preserve the synchronous spawn failure.
      }
    }
    throw error
  }

  const { promise, resolve, reject } = Promise.withResolvers<SshdFixture>()
  let addr = ''
  let userKey = ''
  let rsaKey = ''
  let knownHosts = ''
  let helperKillFile = ''
  let portsTools = ''
  let hostKeyCue = ''
  const lines: string[] = []
  // A line can split across pipe chunks; hold the partial tail so READY is
  // never missed (the same hazard nocxify-journey.spec.ts records).
  let remainder = ''
  let settled = false
  const stdoutClosed =
    !proc.stdout || proc.stdout.destroyed || proc.stdout.readableEnded
      ? Promise.resolve()
      : new Promise<void>((resolveStdout) => {
          const done = () => {
            proc.stdout?.off('end', done)
            proc.stdout?.off('close', done)
            proc.stdout?.off('error', done)
            resolveStdout()
          }
          proc.stdout?.once('end', done)
          proc.stdout?.once('close', done)
          proc.stdout?.once('error', done)
        })
  const waitForStdoutDrain = async (): Promise<void> => {
    if (proc.pid === undefined) return
    let drainTimer: ReturnType<typeof setTimeout> | undefined
    try {
      await Promise.race([
        stdoutClosed,
        new Promise<void>((resolveDrain) => {
          drainTimer = setTimeout(resolveDrain, SHUTDOWN_GRACE_MS)
          drainTimer.unref?.()
        }),
      ])
    } finally {
      if (drainTimer !== undefined) clearTimeout(drainTimer)
    }
  }
  const failStart = async (buildError: () => Error): Promise<void> => {
    if (settled) return
    settled = true
    clearTimeout(timer)
    try {
      await stopProcess(proc)
    } catch {
      // Preserve the startup failure as the rejection reason.
    }
    try {
      await waitForStdoutDrain()
    } catch {
      // Preserve the startup failure as the rejection reason.
    }
    try {
      removeFixtureArtifacts(portsTools, hostKeyCue, portsToolsRoot)
    } catch {
      // Preserve the startup failure as the rejection reason.
    }
    reject(buildError())
  }
  const timer = setTimeout(() => {
    void failStart(() => new Error(`e2e-sshd did not print READY: ${lines.join('|')}`))
  }, opts.readyTimeoutMs ?? 30_000)
  proc.stdout?.on('data', (chunk: Buffer) => {
    remainder += chunk.toString()
    const parts = remainder.split('\n')
    remainder = parts.pop() ?? ''
    for (const line of parts) {
      const trimmed = line.trim()
      if (!trimmed) continue
      lines.push(trimmed)
      if (trimmed.startsWith('ADDR=')) addr = trimmed.slice(5)
      if (trimmed.startsWith('USERKEY=')) userKey = trimmed.slice(8)
      if (trimmed.startsWith('RSAKEY=')) rsaKey = trimmed.slice(7)
      if (trimmed.startsWith('KNOWNHOSTS=')) knownHosts = trimmed.slice(11)
      if (trimmed.startsWith('HELPERKILL=')) helperKillFile = trimmed.slice(11)
      if (trimmed.startsWith('PORTSTOOLS=')) portsTools = trimmed.slice(11)
      if (trimmed.startsWith('HOSTKEYCUE=')) hostKeyCue = trimmed.slice(11)
      if (trimmed === 'READY' && addr && userKey && knownHosts && !settled) {
        settled = true
        clearTimeout(timer)
        const [host, port] = addr.split(':')
        resolve({
          proc,
          host,
          port: Number(port),
          userKey,
          user: randomUUID().replaceAll('-', ''),
          // Only when the fixture minted one: undefined is "this host accepts
          // no RSA key", which is every caller that predates `-rsa-key`.
          rsaKey: rsaKey === '' ? undefined : rsaKey,
          knownHosts,
          helperKillFile,
          portsTools,
          portsToolsRoot: portsToolsRoot === '' ? undefined : portsToolsRoot,
          hostKeyCue,
          lines: () => lines,
        })
      }
    }
  })
  proc.once('error', (error) => {
    void failStart(() => new Error(`e2e-sshd failed to start: ${error.message}`))
  })
  proc.on('exit', (code) => {
    void failStart(() => new Error(`e2e-sshd exited early (${code}): ${lines.join('|')}`))
  })
  return promise
}

/**
 * The number of connections that have COMPLETED authentication, counted one
 * event per `AUTH=` line emitted by the fixture under stdoutMu.
 */
export function authenticatedConnections(fixture: SshdFixture): number {
  return fixture.lines().filter((line) => line.startsWith('AUTH=')).length
}

/**
 * The number of connections that COMPLETED authentication as `user`, from the
 * fixture's per-login `AUTH_USER=<user>` event stream (Q6/C4).
 */
export function authenticatedConnectionsForUser(fixture: SshdFixture, user: string): number {
  const target = `AUTH_USER=${user}`
  return fixture.lines().filter((line) => line === target).length
}

/**
 * The number of TCP connections accepted by the fixture's SSH accept loop
 * (`ACCEPT=`), including handshakes that fail during key exchange before
 * userauth (Q8/C3 zero-retry proof).
 */
export function acceptedConnections(fixture: SshdFixture): number {
  return fixture.lines().filter((line) => line.startsWith('ACCEPT=')).length
}

/**
 * The number of accepted connections whose SSH handshake failed before
 * completing authentication (`HANDSHAKE_FAILED=`).
 */
export function failedHandshakes(fixture: SshdFixture): number {
  return fixture.lines().filter((line) => line.startsWith('HANDSHAKE_FAILED=')).length
}

/**
 * The number of connections that reached USER AUTHENTICATION at all — one
 * `CONN=` line each, printed when the client's first attempt of a real method
 * arrives after key exchange.
 */
export function authAttempts(fixture: SshdFixture): number {
  return fixture.lines().filter((line) => line.startsWith('CONN=')).length
}

/**
 * Replace the host key the fixture presents to the NEXT connection, and answer
 * once the far side has answered THIS exact cue.
 *
 * Publishes the cue atomically (write temp + rename, matching far-helper-faults.ts)
 * and matches only the trailing ` cue=<nonce>` field so an earlier rotation or
 * failure can never be mistaken for this request's answer.
 */
export async function rotateHostKey(fixture: SshdFixture, nonce: string): Promise<void> {
  if (fixture.hostKeyCue === '') {
    throw new Error('this fixture was started without -host-key-cue')
  }
  const field = ` cue=${nonce}`
  const beside = `${fixture.hostKeyCue}.${nonce}.tmp`
  writeFileSync(beside, nonce + '\n', { mode: 0o600 })
  renameSync(beside, fixture.hostKeyCue)
  const deadline = Date.now() + 10_000
  for (;;) {
    for (const line of fixture.lines()) {
      if (line.startsWith('HOSTKEYROTATED=') && line.endsWith(field)) return
      if (line.startsWith('HOSTKEYROTATEFAILED=') && line.endsWith(field)) {
        throw new Error(`the fixture could not rotate its host key: ${line}`)
      }
    }
    if (Date.now() > deadline) {
      throw new Error(`the fixture did not answer the rotation cue ${nonce}`)
    }
    const { promise, resolve } = Promise.withResolvers<void>()
    setTimeout(resolve, 25)
    await promise
  }
}

/**
 * The SHA256 fingerprint of a host key, from its known_hosts line, in the form
 * every nocx surface uses (`SHA256:` + base64, no padding) — the identity a
 * host record is keyed by (ADR-727g63tr decision 1).
 *
 * The line's format is `hosts keytype blob` — the shape `knownhosts.Line`
 * writes (`[127.0.0.1]:2222 ssh-ed25519 AAAAC3Nza…`), where `hosts` may be
 * several comma-separated names and `keytype` is the algorithm's name
 * (`ssh-ed25519`), not key material. The fingerprint is the hash of the blob
 * alone, so it is the THIRD field; hashing the second hashes the eleven ASCII
 * characters of the algorithm's name, which no host's key ever hashes to.
 */
export function hostKeyFingerprint(knownHostsLine: string): string {
  const fields = knownHostsLine.trim().split(/\s+/)
  const blob = Buffer.from(fields[2] ?? '', 'base64')
  return 'SHA256:' + createHash('sha256').update(blob).digest('base64').replace(/=+$/, '')
}

/**
 * Record an integration method for a host, through the same
 * connections.setIntegrationMethod a person's answer to the connect-time ask
 * calls. A saved connection has no method of its own any more (ADR-727g63tr
 * decision 1), so a spec that needs its host at script or raw — or one that
 * must not be asked at connect — answers HERE instead of carrying a profile
 * option that no longer exists. Choosing helper also records the machine's
 * consent, which is what a person answering the dialog does.
 */
export async function recordHostMethod(
  page: Page,
  endpoint: { port: number; token: string },
  fingerprint: string,
  method: 'raw' | 'script' | 'helper',
): Promise<void> {
  await rpc(page, endpoint, 'connections.setIntegrationMethod', { fingerprint, method })
}

/** Prove the fixture still serves SSH immediately before a caller opens it.
 * READY proves startup, not that a later stage left the listener alive. Read
 * the server's banner without authenticating, so connection-count assertions
 * still count only the product's authenticated connections. */
export async function assertSshdReady(fixture: SshdFixture): Promise<void> {
  const { proc, host, port } = fixture
  if (proc.exitCode !== null || proc.signalCode !== null || proc.killed) {
    throw new Error(
      `e2e-sshd is not running: exit=${proc.exitCode}, signal=${proc.signalCode}, killed=${proc.killed}`,
    )
  }
  await new Promise<void>((resolve, reject) => {
    const socket = createConnection({ host, port })
    let banner = ''
    const finish = (error?: Error) => {
      proc.off('exit', exited)
      socket.removeAllListeners()
      socket.destroy()
      if (error) reject(error)
      else resolve()
    }
    const exited = (code: number | null, signal: NodeJS.Signals | null) =>
      finish(new Error(`e2e-sshd exited during readiness: exit=${code}, signal=${signal}`))
    proc.once('exit', exited)
    socket.setTimeout(10_000, () => finish(new Error('e2e-sshd did not send an SSH banner')))
    socket.on('error', (error) => finish(new Error(`e2e-sshd readiness failed: ${error.message}`)))
    socket.on('end', () => finish(new Error('e2e-sshd closed before its SSH banner')))
    socket.on('data', (chunk: Buffer) => {
      banner += chunk.toString()
      if (
        banner
          .split('\n')
          .slice(0, -1)
          .some((line) => line.startsWith('SSH-2.0-'))
      )
        finish()
    })
  })
}

/**
 * Call one JSON-RPC method over the real backend socket, from the page.
 *
 * The page is the only place in this suite with a WebSocket client, and the
 * socket is token-gated, so a spec that wants to seed state the way Settings
 * would goes through it.
 *
 * **Only the frame carrying THIS request's id is the answer.** The same socket
 * also carries server-initiated notifications, which have no id at all
 * (`session.exit`, `session.ack`, `connections.passwordRequest` …), and the
 * data plane sends binary frames on it. A reader that takes the first frame to
 * arrive answers a call with `undefined` whenever a notification was ahead of
 * its reply, and one that parses a binary frame throws inside the handler
 * (nocx-oalo1.11.4). Every spec's private copy used to do the first; this is
 * the one they now share.
 */
export async function rpc<T>(
  page: Page,
  endpoint: { port: number; token: string },
  method: string,
  params: unknown,
): Promise<T> {
  return page.evaluate(
    ({ port, token, method, params }) =>
      new Promise<T>((resolve, reject) => {
        const id = 1
        const ws = new WebSocket(`ws://127.0.0.1:${port}/session`, [`nocx.token.${token}`])
        // This socket is not the app's, and `captureAppSocket` must not adopt
        // it: it closes as soon as its reply arrives, so a call addressed to it
        // afterwards would never be answered.
        ;(ws as WebSocket & { __nocxAux?: true }).__nocxAux = true
        const timer = setTimeout(() => reject(new Error(`rpc ${method} timed out`)), 15_000)
        ws.onopen = () => ws.send(JSON.stringify({ jsonrpc: '2.0', id, method, params }))
        ws.onmessage = (ev: MessageEvent) => {
          if (typeof ev.data !== 'string') return
          const msg = JSON.parse(ev.data) as {
            id?: number
            result?: T
            error?: { message?: string }
          }
          if (msg.id !== id) return
          clearTimeout(timer)
          ws.close()
          if (msg.error) reject(new Error(`${method}: ${msg.error.message ?? 'rpc error'}`))
          else resolve(msg.result as T)
        }
        ws.onerror = () => {
          clearTimeout(timer)
          reject(new Error(`${method}: websocket error`))
        }
      }),
    { port: endpoint.port, token: endpoint.token, method, params },
  )
}

/**
 * Remember the app's OWN socket, so a call can be made on it.
 *
 * WHY THE APP'S SOCKET AND NOT `rpc`. A session belongs to the connection that
 * opened it: `agent.ask` answers "unknown sessionId" for a session the calling
 * connection does not own (internal/transport/ws_agent.go). `rpc` deliberately
 * opens a socket of its own, which is what makes it safe for seeding state and
 * useless for a question about a pane already on screen. Wrapping `send`
 * records the instance rather than reading a transcript, exactly as
 * notification-osc.spec.ts records notify.raise, and it changes nothing about
 * the socket: the frame this spec adds is one more frame on the real wire.
 *
 * Installed as an init script, so the app's first send is not missed.
 */
export async function captureAppSocket(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const recorder = window as unknown as { __nocxAppSocket?: WebSocket }
    const send = WebSocket.prototype.send
    WebSocket.prototype.send = function (this: WebSocket, data: Parameters<typeof send>[0]) {
      // Only a live socket is worth remembering, and never one `rpc` opened for
      // itself — it is closed again the moment its reply lands, and the last
      // recorded instance would then be a socket nothing can answer on.
      const aux = (this as WebSocket & { __nocxAux?: true }).__nocxAux === true
      if (!aux && this.readyState === WebSocket.OPEN) recorder.__nocxAppSocket = this
      return send.call(this, data)
    }
  })
}

/**
 * Call one JSON-RPC method on the socket the app opened (captureAppSocket).
 *
 * The frame carries an id far above anything the app's own counter reaches, so
 * a reply is never mistaken for one of the app's; the app sees a reply to an id
 * it does not know and drops it, as it drops any notification it did not ask
 * for. The wait is on THIS request's id and nothing else, the same rule `rpc`
 * states at length.
 */
export async function rpcOnAppSocket<T>(
  page: Page,
  method: string,
  params: unknown,
  timeoutMs = 30_000,
): Promise<T> {
  return page.evaluate(
    ({ method, params, timeoutMs }) =>
      new Promise<T>((resolve, reject) => {
        const ws = (window as unknown as { __nocxAppSocket?: WebSocket }).__nocxAppSocket
        if (ws === undefined || ws.readyState !== WebSocket.OPEN) {
          reject(new Error(`${method}: the app has no open socket to answer on`))
          return
        }
        const id = 987_654_321
        const timer = setTimeout(() => reject(new Error(`rpc ${method} timed out`)), timeoutMs)
        const onMessage = (ev: MessageEvent) => {
          if (typeof ev.data !== 'string') return
          let msg: { id?: number; result?: T; error?: { message?: string } }
          try {
            msg = JSON.parse(ev.data) as typeof msg
          } catch {
            return
          }
          if (msg.id !== id) return
          clearTimeout(timer)
          ws.removeEventListener('message', onMessage)
          if (msg.error) reject(new Error(`${method}: ${msg.error.message ?? 'rpc error'}`))
          else resolve(msg.result as T)
        }
        ws.addEventListener('message', onMessage)
        ws.send(JSON.stringify({ jsonrpc: '2.0', id, method, params }))
      }),
    { method, params, timeoutMs },
  )
}
