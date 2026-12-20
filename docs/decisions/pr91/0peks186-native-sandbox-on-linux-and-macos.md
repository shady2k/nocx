# ADR-0peks186 — Native sandboxed tabs on Linux and macOS

- **Date:** 2026-12-20
- **Status:** Accepted requirements; platform mechanisms await validation.
- **Scope:** [Draft PR #91](https://github.com/shady2k/nocx/pull/91), `nocx-vymh1`.
- **Supersedes:** [the filesystem-only boundary](0036-native-per-tab-filesystem-sandbox.md)
  and conflicting exclusions in the sandbox decisions on this branch.
  Retains [pane grants](0043-sandbox-grants-and-the-shield-entry.md) and
  [workspace defaults](0044-sandbox-command-statistics-and-workspace-profiles.md).

## Decision

A local sandbox tab runs the host's native shell, libraries, toolchain and
executables on the host kernel. A Mac runs Darwin binaries, including explicitly
granted Homebrew tools. Linux runs the installed distribution's binaries.
A VM, guest image, substitute userspace or remote execution would change what
the user builds and tests. None is a fallback. The remote proxy carries traffic
only. The current draft implements an earlier, narrower contract.

Treat the shell, startup files, workspace and every descendant as untrusted.
The backend resolves a profile into an immutable grant before any user code
runs. Bind it to the pane and session incarnation (AD-7). Every split in a
sandbox tab inherits the restrictions. Reattachment preserves them; changing
them requires a replacement session. Close terminates descendants and revokes
their routes. A concurrent ordinary tab keeps its own access.

## Files and host services

Start with no host file access. Expose only the required native runtime
read-only, minimal devices, a private HOME, temporary and configuration
directories, and explicitly selected read-only or read-write mounts or grants.
Show the effective roots before launch. Writes to shared writable roots
change the host. A workspace can contain secrets; granting it exposes them.
Neither PATH, Git metadata nor shell configuration authorizes additional roots.

Enforce lookup, enumeration, metadata access, reads, execution and mutations
at the OS boundary, including links, renames and concurrent path replacement.
Reject grants whose overlaps or aliases defeat a restriction. Exclude host
credentials, other sessions, host process handles and ambient IPC. Start from
an allowed environment and descriptor set. Never inherit agent sockets,
connected network descriptors or proxy credentials.

Backend actions on behalf of the tab (including Files, Git, transfers, agent
tools and forwarding) must use the same restricted view and route or refuse
the operation. A host service must never reopen a sandbox-supplied path or
dial a destination with its own unrestricted authority.

## Network

Choose destination policy independently of routing. Support offline, restricted
(default deny with explicit destinations and ports) and unrestricted access.
For online profiles choose direct or mandatory remote proxy. Apply restrictions
before forwarding, including in proxy mode. Host loopback, LAN and link-local
services require explicit permission. No implicit inbound forwarding.

In proxy mode only a trusted gateway outside the sandbox can reach the proxy.
Every allowed outbound flow, including DNS, must use that route, even when a
program ignores proxy settings or uses literal addresses. Cover IPv4, IPv6,
TCP and UDP. Block unsupported traffic, including QUIC on a TCP-only proxy.
Show protocol limits before launch. Bind destination checks to the actual
connection; refuse rules the selected proxy cannot enforce. Never resolve
workload names through the host resolver or fall back to direct connections.
Loss of the gateway must leave the block in force and visibly suspend egress.

## Platform validation and release gate

The Go backend selects a native implementation through one interface (AD-2,
AD-8). Probe the requested guarantees before shell startup. Refuse launch
with the missing capability if enforcement cannot be established. Both
platforms must pass before claiming support.

- **Linux:** evaluate private mount, process, IPC and network namespaces with
  host runtime mounts, Landlock and a controlled gateway. Verify behavior
  when unprivileged namespaces are disabled.
- **macOS:** evaluate Seatbelt for file and IPC confinement and a supported
  Network Extension for transparent routing. Prove that two tabs running the
  same executable can be distinguished across fork, exec and helper launches.
  Verify DNS attribution, provider failure, entitlements, signing, installation
  and user approval in the distributed app. A process name or bundle ID alone
  cannot identify a tab. Seatbelt alone cannot redirect traffic.

On each OS, run a native build in a granted project alongside an ordinary tab
and a second sandbox with a different route. Verify hidden host files, denied
writes, link races and blocked IPC through both the shell and application
services. Observe the host interface, resolver and remote endpoint while
children ignore proxy variables, open sockets and retry after proxy failure.
Require positive delivery through the selected proxy, zero direct leaks, no
cross-tab effects and no surviving access after close. Repeat on packaged
builds. Until those results exist, keep the redesign in draft.
