#!/usr/bin/env bash
# Run the CI `frontend` job locally — on the runner's Node, package set and
# core count (nocx-cn86's shape, applied to the last job that had no local
# equivalent).
#
#   scripts/ci-frontend.sh              # the whole job
#   scripts/ci-frontend.sh --frontend   # frontend/ only
#   scripts/ci-frontend.sh --root       # the repo-root gates only
#   NOCX_CI_CPUS=0 scripts/ci-frontend.sh   # uncapped, while iterating
#
# WHY THIS EXISTS. `make ci` ran the frontend gates on the DEVELOPER'S node
# against the developer's install, and ci.yml's own header claimed the Makefile
# "mirrors this same set of checks so green is identical locally and in CI".
# It was not, in three ways that had each already cost a red run:
#
#   node                 host's (v22 here)      setup-node@v7 with '24'
#   frontend/ gates      yes                    yes
#   repo-root gates      NO LOCAL RUNNER        typecheck, lint, format:check
#   spec coverage        NO LOCAL RUNNER        e2e/check-coverage.mjs
#
# The root row is the expensive one. `eslint .` and `prettier --check .` at the
# repo root ran ONLY in the pre-commit hook, where they had been dying on EACCES
# against the e2e container's root-owned output — a crashing gate reports
# nothing, so nothing was reported and 19 lint errors and 15 unformatted files
# accumulated behind it (nocx-z9s9.8). CI grew steps for them; nothing local
# did.
#
# The other two jobs already have their runners: scripts/ci-linux.sh is
# `backend-linux`, e2e/run-in-container.sh is `e2e`. `backend` runs on
# macos-latest and cannot be containerized — see the Makefile's `ci` target for
# what that leaves uncovered.
set -euo pipefail

# Pinned to setup-node's `node-version: '24'`. The runner resolves the newest
# 24.x; naming the major here and letting the tag float keeps the two in step
# without a version this file has to chase.
IMAGE="node:24-bookworm"
REPO="$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)"

RUN_FRONTEND=1
RUN_ROOT=1
case "${1:-}" in
    --frontend) RUN_ROOT=0 ;;
    --root)     RUN_FRONTEND=0 ;;
    "")         ;;
    *)          printf 'usage: %s [--frontend|--root]\n' "$0" >&2; exit 2 ;;
esac

if ! command -v docker >/dev/null 2>&1 || ! docker version >/dev/null 2>&1; then
    printf 'ci-frontend: Docker/OrbStack is required.\n' >&2
    exit 1
fi

# The runner's capacity, for the same reason scripts/ci-linux.sh and
# e2e/run-in-container.sh both default to it: ubuntu-latest on a public repo is
# 4 vCPU, and a vitest suite with timers in it is a different suite on a
# developer's core count. NOCX_CI_CPUS=0 opts out.
CPUS="${NOCX_CI_CPUS:-4}"

# One heavy containerized run at a time on this machine.
. "$(dirname "$0")/gate-lock.sh"
trap gate_lock_release EXIT INT TERM
gate_lock_acquire

cpu_flag=()
[ "$CPUS" != "0" ] && cpu_flag=(--cpus "$CPUS")

# BOTH node_modules trees in named volumes, never on the bind mount. The host's
# are macOS/arm64 artefacts and the container's are Linux: sharing them leaves
# the host holding @rollup/rollup-linux-*-gnu where it wants
# @rollup/rollup-darwin-arm64, and `npm test` on the Mac breaks after every
# container run. e2e/run-in-container.sh bought this rule the hard way; these
# are its own volumes so the two runners cannot fight over one install.
#
# AND KEYED BY WORKTREE (nocx-x6z3). The paragraph above separated this runner
# from e2e's, which was one axis short: the names were still global, so two
# WORKTREES running this script at once shared one install. A node_modules tree
# is not a cache — it is an install of one lockfile, and two branches need not
# agree on that lockfile — so the second `npm ci` reinstalls under the first
# one's running vitest and the symptom is ERR_MODULE_NOT_FOUND on a module that
# existed a second earlier. The Go and npm-download caches in the other runners
# are content-addressed and stay shared on purpose; only install trees are
# keyed. cksum over the absolute path: POSIX, stable, and short enough to keep
# `docker volume ls` readable.
WORKTREE_KEY="$(printf '%s' "$REPO" | cksum | cut -d' ' -f1)"
HOST_UID="$(id -u)"
HOST_GID="$(id -g)"
FE_ROOT_VOL="nocx-ci-fe-root-${HOST_UID}-${HOST_GID}-${WORKTREE_KEY}"
FE_FRONTEND_VOL="nocx-ci-fe-frontend-${HOST_UID}-${HOST_GID}-${WORKTREE_KEY}"
docker volume create "$FE_ROOT_VOL" >/dev/null
docker volume create "$FE_FRONTEND_VOL" >/dev/null

# THE TEST PROCESS IS THE HOST USER, NOT ROOT, AND THE CHECKOUT IS READ-ONLY
# (nocx-u1d51). This was the last of the three container gates here that ran its
# job as root over a writable bind mount of the developer's checkout;
# scripts/ci-linux.sh and .githooks/containerized-tests.sh already start as root
# only to chown their named volumes and then `exec setpriv` to the host user
# before the suite. This runner now does the same, and it is the same answer to
# the same question rather than a third one.
#
# Root cost more than it looked. Everything the job wrote landed root-owned on
# the host, one root-owned directory is enough to make `git worktree remove`
# fail forever, and an EXIT trap is no defence against SIGKILL — a run killed by
# an OOM killer or a `docker stop` never runs it. Measured 2026-12-09:
# `python3 -m unittest` wrote scripts/__pycache__ beside the test it imported,
# the removal step deleted the tree around it and then answered `failed to
# delete ... Permission denied`, and a task that had already opened its pull
# request was recorded as a failed run.
#
# So the checkout is mounted read-only, `frontend/dist` — the one path this job
# builds into — is bound writable on top of it, and the build runs AS THE HOST
# USER. What lands there is the developer's own file before and after the run:
# there is no handback to perform and nothing for a killed run to leave behind.
#
# The volume names carry uid/gid as well as the worktree. A volume made by an
# earlier root run holds a root-owned install that a non-root `npm ci` cannot
# replace, so a changed identity gets a new volume instead of a confusing EACCES
# in a directory that looks like a cache.
#
# All three mount points are created HERE, as the host user: docker creates a
# missing mount target as root, which is how a fresh worktree came out of a run
# carrying root-owned ./node_modules and ./frontend/node_modules — and how a
# `frontend/dist` deleted by hand would come back root-owned and unwritable if
# the container failed to start.
mkdir -p "$REPO/node_modules" "$REPO/frontend/node_modules" "$REPO/frontend/dist"

inner='
set -euo pipefail
git config --global --add safe.directory /src

# NO BYTECODE CACHE IN THE CHECKOUT (nocx-u1d51), and this is the flag that
# keeps it true even if the mount is ever writable again: `python3 -m unittest`
# writes __pycache__ beside the module it imports, which here is the host tree
# rather than a volume.
export PYTHONDONTWRITEBYTECODE=1

if [ "$RUN_FRONTEND" = 1 ]; then
  echo "=== frontend: npm ci ==="
  (cd /src/frontend && npm ci --silent)
  echo "=== frontend: format:check ==="; (cd /src/frontend && npm run format:check)
  echo "=== frontend: lint ===";         (cd /src/frontend && npm run lint)
  echo "=== frontend: typecheck ===";    (cd /src/frontend && npm run typecheck)
  echo "=== frontend: test ===";         (cd /src/frontend && npm test)
  echo "=== frontend: build ===";        (cd /src/frontend && npm run build)
fi

if [ "$RUN_ROOT" = 1 ]; then
  echo "=== root: npm ci ==="
  (cd /src && npm ci --silent)
  if [ "$RUN_FRONTEND" != 1 ]; then
    # `--root` ALONE USED TO DIE ON ITS FIRST TYPECHECK: the root tsconfig follows
    # the e2e suite into frontend/src, and those imports resolve through
    # frontend/node_modules — which only the frontend half installed. CI installs
    # both in one job, so this is the same set of installs in the order the
    # isolation of `--root` requires.
    echo "=== root: frontend deps (the e2e typecheck reaches into frontend/) ==="
    (cd /src/frontend && npm ci --silent)
  fi
  echo "=== root: typecheck (the e2e suite) ==="; (cd /src && npm run typecheck)
  echo "=== root: nightly publication decisions ==="; (cd /src && node --test scripts/publish-nightly.test.mjs scripts/product-change.test.mjs)
  echo "=== root: built artifact refusal tests ==="; (cd /src && python3 -m unittest discover -s scripts -p "verify_built_artifact_test.py")
  echo "=== root: Go test JSON summarizer tests ==="; (cd /src && node --test scripts/summarize-go-test-json.test.mjs)
  echo "=== root: lint ===";                      (cd /src && npm run lint)
  echo "=== root: format:check ===";              (cd /src && npm run format:check)
  echo "=== root: every spec file is collected ==="
  (cd /src && node e2e/check-coverage.mjs)
  echo "=== root: the pre-commit hook frontend lock ==="
  (cd /src && node --test .githooks/pre-commit.test.mjs)
fi
'

# A git worktree keeps no .git DIRECTORY — it keeps a .git FILE pointing at
# `<main-repo>/.git/worktrees/<name>`, which is outside the bind mount. The
# container then answers "fatal: not a git repository" at the first git command
# the job runs, and the whole frontend job dies before a single check does.
#
# So mount the common git dir at its own absolute path, which is where the .git
# file's `gitdir:` line says to look. Nothing is written to it: read-only says
# so. Empty for an ordinary checkout, whose .git is a directory already inside
# the mount. Same arrangement, and the same reasoning, as
# e2e/run-in-container.sh — this script was the one runner that never learned
# it, so `make ci-full` could not complete from a worktree at all (nocx-7wkc).
#
# THIS IS WHY THE CHECKOUT IS MOUNTED AT /src AND NOT /work (nocx-u1d51, second
# review of PR #1046). The common dir has to be mounted at its own absolute
# path, and the mount target has to be created by docker inside the container.
# Mount the checkout at /work and a checkout that lives under /work on the host
# puts that target INSIDE the read-only mount: docker cannot create it there and
# answers `read-only file system` (exit 125) before the first check — measured
# in the review box, whose main clone was /work/nocx-u1d51 and whose linked
# worktree was also under /work. At /src the target always falls in the
# container's own writable root filesystem, whatever the host layout, and /src
# is the name scripts/ci-linux.sh already gives it.
git_flag=()
if [ -f "$REPO/.git" ]; then
    git_common="$(git -C "$REPO" rev-parse --path-format=absolute --git-common-dir 2>/dev/null || true)"
    [ -n "$git_common" ] && git_flag=(-v "$git_common:$git_common:ro")
fi

printf '=== frontend job on %s — %s cpus ===\n' "$IMAGE" "$CPUS"
exec docker run --rm -i \
    ${cpu_flag[@]+"${cpu_flag[@]}"} \
    ${git_flag[@]+"${git_flag[@]}"} \
    -v "$REPO:/src:ro" \
    -v "$REPO/frontend/dist:/src/frontend/dist" \
    -v "$FE_ROOT_VOL":/src/node_modules \
    -v "$FE_FRONTEND_VOL":/src/frontend/node_modules \
    -e RUN_UID="$HOST_UID" -e RUN_GID="$HOST_GID" \
    -e HOME=/tmp/nocx-ci-home \
    -e RUN_FRONTEND="$RUN_FRONTEND" \
    -e RUN_ROOT="$RUN_ROOT" \
    -e INNER="$inner" \
    -w /src \
    "$IMAGE" \
    bash -euc '
        # Root for exactly two things: the volumes are chowned before use, and
        # HOME is created where a non-root process can reach it. Every other
        # write this job makes is the host user writing the host user files.
        chown "$RUN_UID:$RUN_GID" /src/node_modules /src/frontend/node_modules
        mkdir -p "$HOME" && chown "$RUN_UID:$RUN_GID" "$HOME"
        exec setpriv --reuid="$RUN_UID" --regid="$RUN_GID" --clear-groups \
            bash -euc "$INNER"
    '
