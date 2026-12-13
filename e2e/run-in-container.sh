#!/usr/bin/env bash
# Run the e2e suite's headless path inside a container.
#
# The boundary is the container: a Linux image has no macOS keychain for
# app.New's startup probe to write to, and no real $HOME of yours to reach.
# See e2e/Dockerfile for why that matters.
#
#   e2e/run-in-container.sh                       # whole suite, both browsers,
#                                                 # one container run each
#   e2e/run-in-container.sh e2e/sidebar.spec.ts   # one spec
#   PW_PROJECTS=chromium e2e/run-in-container.sh  # one browser
#   NOCX_E2E_CPUS=0 e2e/run-in-container.sh       # uncapped, while iterating
#   NOCX_LOG_LEVEL=debug e2e/run-in-container.sh  # the backend says more
#   NOCX_PROVE_FAILURE_CONTEXT=1 e2e/run-in-container.sh e2e/failure-context-proof.spec.ts
#                                                  # runs the one spec that deliberately
#                                                  # fails, to see the failure-context block
#                                                  # (nocx-n14oo.11); skipped otherwise
#
#   NOCX_E2E_IMAGE=<tag>          run that image instead of building one (ci.yml
#                                 builds it; a tag that is not in the image store
#                                 is refused rather than built)
#   NOCX_E2E_CACHE_ROOT=<dir>     mount the npm and Go caches from that host
#                                 directory instead of from named volumes — the
#                                 runner's case, where a volume dies with the job
#                                 (ci.yml restores and saves the directory)
#
# The backend's log is inside the disposable home, at
# .e2e/home/.local/share/nocx-dev/nocx.log. Read it BEFORE the Playwright
# output when a spec fails on a timeout: it named a fixture defect in one line
# after the trace had spent thirteen minutes describing a hidden editor
# (nocx-cbtc).
#
# Everything after the script name is passed to `playwright test`.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# WHO BUILDS THE IMAGE.
#
# By default this script does, exactly as it always has: one `docker build`
# whose own layer cache makes the second run fast, which is the whole story on
# a developer's machine. A runner is not that machine — it starts with no image
# and the same build measured 22 minutes there on 2026-09-17 (run 35205572891,
# 09:31:32 → 09:53:50; 9–16 minutes in the run before it). So ci.yml builds the
# image with buildx's Actions-layer cache and hands the result in:
#
#   NOCX_E2E_IMAGE   the tag to RUN, built by somebody else. Set, this script
#                    builds nothing — and REFUSES rather than falling back to a
#                    build when the tag is not in the image store, because a
#                    run against a silently different image is worse than one
#                    that does not start.
#
# Unset, everything below is what it always was, tag and message included.
image="${NOCX_E2E_IMAGE:-nocx-e2e:local}"
if [ -n "${NOCX_E2E_IMAGE:-}" ]; then
    if ! docker image inspect "$image" >/dev/null 2>&1; then
        echo "NOCX_E2E_IMAGE=$image is not in this machine's image store." >&2
        echo "Build it (unset NOCX_E2E_IMAGE) or point the variable at a tag that exists." >&2
        exit 1
    fi
    echo "=== using $image (provided by NOCX_E2E_IMAGE, not built here) ==="
else
    echo "=== building $image (cached after the first run) ==="
    docker build -q -f "$repo_root/e2e/Dockerfile" -t "$image" "$repo_root/e2e" >/dev/null
fi

# node_modules and the Go build cache live outside the bind mount: the host's
# are macOS/arm64 artefacts and the container is Linux, so sharing them
# produces "cannot execute binary file" at best and a silently wrong build at
# worst.
#
# BOTH node_modules trees, not just the root one. The entry script runs `npm ci`
# in frontend/ too, and with that directory bind-mounted the container's Linux
# install landed on the host's — which npm then reported on the Mac as
# "Cannot find module '@rollup/rollup-darwin-arm64'", because it was holding
# @rollup/rollup-linux-arm64-gnu instead. `npm test` on the host broke after
# every container run until this line existed.
# AND KEYED BY WORKTREE (nocx-x6z3) — the two node_modules trees, not the Go
# cache. The split is what the volume holds, not which runner owns it. A
# node_modules tree is the PRODUCT OF ONE LOCKFILE, two branches need not agree
# on that lockfile, and `npm ci` writes it by deleting the directory and
# reinstalling; two worktrees doing that at once tear the tree out from under
# each other's running test process, and the symptom is ERR_MODULE_NOT_FOUND on
# a module that existed a second earlier. Go's build cache is content-addressed
# — one key always means the same bytes, writers only add — so concurrent access
# is its normal operating mode, and keying it per worktree would buy nothing and
# cost every new worktree a cold first run. Observed 2026-08-17: two worktrees'
# hooks fighting over one install, twice in one session.
WORKTREE_KEY="$(printf '%s' "$repo_root" | cksum | cut -d' ' -f1)"
NODE_VOL="nocx-e2e-node-${WORKTREE_KEY}"
FENODE_VOL="nocx-e2e-fenode-${WORKTREE_KEY}"
docker volume create "$NODE_VOL" >/dev/null
docker volume create "$FENODE_VOL" >/dev/null

# AND THE THREE CACHES, WHICH A RUNNER CANNOT KEEP IN A VOLUME (nocx-trkgm).
#
# Locally they are named volumes, shared across worktrees on purpose for the
# reason the paragraph above gives: a cache entry is content-addressed, so two
# branches on two lockfiles cannot write different bytes under one key. Each of
# the three holds a measured failure:
#
#   npm         with no /root/.npm every run re-fetches the whole dependency
#               tree from the registry, so a slow or IPv6-only route turns
#               `npm ci` into ETIMEDOUT and the suite dies before a spec starts
#               (measured 2026-08-30: five consecutive runs exited 146 there;
#               nocx-7jt3u).
#   go-build    the helper artifacts and nocx-server are compiled by the stand
#               on every run, so with no build cache every one of those
#               compilations happens against nothing.
#   go-mod      globalSetup builds cmd/nocx-server before a single spec runs, so
#               with no /root/go/pkg/mod the build re-downloads the whole module
#               graph each time and the suite dies in globalSetup when DNS
#               blinks — three times on 2026-08-18, each one indistinguishable
#               at a glance from a real failure:
#                 proxy.golang.org ... server misbehaving
#                 Error: Command failed: go build -o /work/.e2e/nocx-server ./cmd/nocx-server
#
# A VOLUME CANNOT OUTLIVE THE RUNNER, and that is what makes the local answer
# the wrong one in CI rather than merely a different one: every job gets a fresh
# machine, so all three volumes are created EMPTY in every job and thrown away
# with it. NOCX_E2E_CACHE_ROOT is a directory on the HOST that the job restored
# from the Actions cache (ci.yml) and saves back afterwards, and setting it is
# what switches these three mounts. The two node_modules volumes above do not
# switch: their contents are the product of one lockfile, and `npm ci` rebuilds
# them in 24 s — measured, against 22 minutes of image build in the same job.
#
# Only these three mounts change. The two node_modules volumes above, the bind
# mount of the repo itself and the .e2e/ home are untouched, so the run a
# developer gets and the run CI gets differ in where three caches are kept and
# in nothing else.
cache_root="${NOCX_E2E_CACHE_ROOT:-}"
if [ -n "$cache_root" ]; then
    # Made here, as this user, rather than left to docker: without it the
    # daemon would create a missing bind SOURCE itself, as root, before a byte
    # was written. With it the top of the tree is the runner's, and only what
    # the container writes inside is root-owned — which is what the Actions
    # cache reads back, as a non-root user, and can: measured after a full run
    # on 2026-09-17, 12558 files and 0 of them unreadable, mode 0755/0644 by the
    # container's umask 022. Nothing chowns them back, and the runner never has
    # to remove them — runner.temp dies with the VM.
    mkdir -p "$cache_root/npm" "$cache_root/go-build" "$cache_root/go-mod"
    NPM_CACHE="$cache_root/npm:/root/.npm"
    GO_CACHE="$cache_root/go-build:/root/.cache/go-build"
    GO_MOD="$cache_root/go-mod:/root/go/pkg/mod"
else
    docker volume create nocx-e2e-npmcache >/dev/null
    docker volume create nocx-e2e-gocache >/dev/null
    docker volume create nocx-e2e-gomod >/dev/null
    NPM_CACHE="nocx-e2e-npmcache:/root/.npm"
    GO_CACHE="nocx-e2e-gocache:/root/.cache/go-build"
    GO_MOD="nocx-e2e-gomod:/root/go/pkg/mod"
fi

# -t only when there is a terminal to attach: the same script runs from a
# scripted context, where docker refuses "the input device is not a TTY".
tty_flag=()
[ -t 0 ] && [ -t 1 ] && tty_flag=(-t)

# The +"…" guard is not decoration: under `set -u`, bash 3.2 — still /bin/bash
# on macOS — treats an EMPTY array expansion as an unbound variable.
# Who to hand the run's output back to.
#
# The container runs as root on a bind-mounted repo, so everything it writes —
# .e2e/ (the disposable home) and test-results/ — lands root-owned in the
# developer's checkout. That is not merely untidy: `npx eslint .` and
# `npx prettier --check .` walk the filesystem, and both died on EACCES before
# examining a single file, so the local gate was broken by the local test run
# (nocx-z9s9.8). Ignore rules do not help — the walker fails while expanding the
# directory, before any ignore applies.
#
# Passed in rather than guessed inside: only out here is there a host user to
# ask about.
# UNCAPPED by default, on the owner's decision of 2026-08-11: a test must
# never depend on timing, so this stops throttling the host to imitate a
# slower one.
#
# It defaulted to 4 — ubuntu-latest's vCPU count — from 2026-08-07, on the
# reasoning that the container had made the two runs identical in software and
# left them different in capacity (the suite took 6.3 minutes here and 10.6 on
# the runner), and that every failure surviving the move to the container was
# a timing one visible only on the slower side: a bell racing a tab open, a
# command snapshot arriving past its budget, a drag losing focus.
#
# Each of those is now read as a defect in the spec rather than a reason to
# slow the machine down. Throttling made them reproducible, which kept them
# alive: a spec that waits on an observable state change instead of a duration
# passes at any speed, and one that does not is broken on a fast machine too —
# it just has not been caught yet.
#
# The cap also could not deliver what it promised, and the reason is the one
# thing about this container that is NOT the runner. e2e/Dockerfile pins no
# --platform, deliberately (its ARCHITECTURE note has the argument): the image
# is built for the host, so a developer runs linux/arm64 natively and CI runs
# linux/amd64 natively. Same recipe, same packages, same command — different
# machine code, at native speed on both sides. Capping cores does not turn one
# into the other; it produces a third machine with timings unlike either.
#
# Do not read scripts/ci-linux.sh's paragraph onto this file. THAT image does
# pin --platform=linux/amd64 and therefore does run emulated on a Mac, which is
# the opposite call for the opposite reason: being the runner is its whole
# purpose, and it runs Go tests rather than two browser engines. This comment
# claimed the same about this image until 2026-08-12 and it was simply untrue —
# `docker image inspect nocx-e2e:local --format '{{.Architecture}}'` says which.
# nocx-2h08 is the standing example of the timing gap that remains.
#
# NOCX_E2E_CPUS=<n> caps it again for bisecting a suspected concurrency
# defect. That is a debugging tool, not the gate — the same knob, with the
# same meaning, as `scripts/ci-linux.sh`.
# Capped by default, for the same reason as scripts/ci-linux.sh: the argument
# against caps is about what the run measures, not about what it costs a laptop
# that is also running agents. NOCX_E2E_CPUS=0 restores the uncapped run.
cpus="${NOCX_E2E_CPUS:-4}"

# One heavy containerized run at a time on this machine.
. "$(dirname "$0")/../scripts/gate-lock.sh"
trap gate_lock_release EXIT INT TERM
gate_lock_acquire

cpu_flag=()
# An `if`, not `[ … ] && …`: under `set -e` a false test as the last command
# of a && list exits the script, so with 0 as the default the one-liner this
# replaced would have made the uncapped path terminate silently before docker
# ever ran.
if [ "$cpus" != "0" ]; then
  cpu_flag=(--cpus "$cpus")
fi

# THE CONTAINER'S OWN MEMORY CEILING (nocx-n7yrq), and it is a cap rather than a
# second gate: the same command, the same two browsers, the same specs.
#
# This container was the largest single consumer of the merged-tree gate.
# Measured 2026-10-05 on w-n7yrq at 7e6004254, one `docker run` per browser and
# each one's own cgroup `memory.peak`: chromium 3.88 GB, webkit 4.59 GB. Docker
# here sets no memory limit of its own, so all of that is charged to a 12 GB
# host shared with other agents, and the kill it earned was the KERNEL's global
# OOM (`oom-kill:constraint=CONSTRAINT_NONE ... global_oom`) — which takes
# whatever process it likes, in this repo or in somebody else's.
#
# 6 GiB is headroom, deliberately: above every measured peak, so an ordinary run
# is not slowed or failed by it, and below the host's total, so the container's
# own cgroup OOM fires before the host's global one. Docker then allows the same
# amount again as swap while --memory-swap is unset, and that is left alone on
# purpose — it is the headroom a transient overshoot is meant to spill into
# rather than being killed for. THE TRADE, stated: a genuine overshoot now dies
# INSIDE this container, where the log and the exit status say so, instead of
# taking the host's other work down with it. Raise it with NOCX_E2E_MEM when a
# new spec legitimately needs more, and say in that commit what was measured;
# NOCX_E2E_MEM=0 removes the cap.
e2e_mem="${NOCX_E2E_MEM:-6g}"
mem_flag=()
if [ "$e2e_mem" != "0" ]; then
  mem_flag=(--memory "$e2e_mem")
fi

# A git worktree keeps no .git DIRECTORY — it keeps a .git FILE pointing at
# `<main-repo>/.git/worktrees/<name>`, which is outside the bind mount. The
# container then answers "fatal: not a git repository", and because
# container-entry.sh builds nocx-server with `go build` — which stamps VCS
# info, deliberately spelled the same way here as on CI — the run dies before
# a single spec starts.
#
# So mount the common git dir at its own absolute path, which is where the
# .git file's `gitdir:` line says to look. Nothing is written to it: read-only
# says so, and the only reader is `go build` asking what commit this is.
#
# Empty for an ordinary checkout, whose .git is a directory already inside the
# mount. This is what lets the suite run from an Orca-managed worktree, which
# is where the git-manager epic was built.
git_flag=()
if [ -f "$repo_root/.git" ]; then
  git_common="$(git -C "$repo_root" rev-parse --path-format=absolute --git-common-dir 2>/dev/null || true)"
  [ -n "$git_common" ] && git_flag=(-v "$git_common:$git_common:ro")
fi

# ONE CONTAINER PER BROWSER, which is what ci-e2e does and what this script
# did not.
#
# The stand is one nocx-server, one vite and one disposable home per RUN, and
# playwright.config.ts pins `workers: 1` — so a single run carrying both
# projects walks the whole suite in chromium and then walks it again in webkit
# against the state the first walk left behind. `stand.ts` wipes `.e2e/home`
# when it starts, so a second RUN is clean; a second PROJECT inside one run is
# not.
#
# Measured 2026-08-31 (nocx-6wgcw), same image and machine, `main` at ac06a437:
# mixed 460 passed / 12 failed, webkit alone 234 passed / 1 failed, and every
# one of those twelve green when run by itself. That is the gap AGENTS.md
# warns about — "its failure set is not CI's" — and it was this script's doing
# rather than a fact about container WebKit.
#
# PW_PROJECTS still selects a subset, and with one project named there is
# exactly one run, so nothing about the single-browser path changes.
projects_to_run=()
if [ -n "${PW_PROJECTS:-}" ]; then
  IFS=',' read -r -a projects_to_run <<< "$PW_PROJECTS"
else
  projects_to_run=(chromium webkit)
fi

run_one() {
  # NO CORE DUMPS (nocx-atpw5.1.40). playwright.config.ts says a crashing
  # browser "can write a multi-gigabyte core dump in seconds ... handled outside
  # the repo by capping dump size". Nothing in the repo did, and the container's
  # writable layer is exactly the place a run holds gigabytes and gives them back
  # when it exits — the shape the ci-e2e leg died in: 12 G free at the end, a
  # run that hit ENOSPC at test 213 of 227. The browsers are the only processes
  # in this container that dump, and their failure is still their exit status.
  docker run --rm -i --ulimit core=0 ${tty_flag[@]+"${tty_flag[@]}"} \
    ${cpu_flag[@]+"${cpu_flag[@]}"} \
    ${mem_flag[@]+"${mem_flag[@]}"} \
    ${git_flag[@]+"${git_flag[@]}"} \
    -v "$repo_root:/work" \
    -v "$NODE_VOL":/work/node_modules \
    -v "$FENODE_VOL":/work/frontend/node_modules \
    -v "$NPM_CACHE" \
    -v "$GO_CACHE" \
    -v "$GO_MOD" \
    -e PW_PROJECTS="$1" \
    -e PW_WORKERS="${PW_WORKERS:-}" \
    -e PW_MIN_FREE_GB="${PW_MIN_FREE_GB:-}" \
    -e NOCX_LOG_LEVEL="${NOCX_LOG_LEVEL:-}" \
    -e NOCX_PROVE_FAILURE_CONTEXT="${NOCX_PROVE_FAILURE_CONTEXT:-}" \
    -e NOCX_SOAK_MINUTES="${NOCX_SOAK_MINUTES:-}" \
    -e NOCX_E2E_SHARD_FILES="${NOCX_E2E_SHARD_FILES:-}" \
    -e NOCX_E2E_SHARD="${NOCX_E2E_SHARD:-}" \
    -e NOCX_E2E_SHARD_TOTAL="${NOCX_E2E_SHARD_TOTAL:-}" \
    -e NOCX_E2E_HOST_UID="$(id -u)" \
    -e NOCX_E2E_HOST_GID="$(id -g)" \
    -w /work \
    "$image" \
    bash -euo pipefail /work/e2e/container-entry.sh "${@:2}"
}

# `fail-fast: false`, as ci-e2e has it: one browser's failure must not hide
# what the other would have said. The exit status is the first failure's, so a
# red run is still red.
#
# Two spellings below are deliberate, both of them the trap this file already
# records above `cpu_flag`: `$?` is read in the `else` branch, where it is
# still run_one's status and not the `!` that would have inverted it; and the
# status is updated with a full `if` rather than a `[ … ] && …`, whose false
# test as the last command of a clause exits the script under `set -e`.
status=0
for project in "${projects_to_run[@]}"; do
  project="${project// /}"
  if [ -z "$project" ]; then
    continue
  fi
  if [ "${#projects_to_run[@]}" -gt 1 ]; then
    printf '\n=== %s ===\n' "$project" >&2
  fi
  if run_one "$project" "$@"; then
    :
  else
    rc=$?
    if [ "$status" -eq 0 ]; then
      status=$rc
    fi
  fi
done
exit "$status"
