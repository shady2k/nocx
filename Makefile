.PHONY: all init build build-server dev dev-web lint format test clean connect ci ci-full \
        ci-backend ci-linux ci-mac ci-os-split ci-local-ssh-split ci-frontend ci-e2e \
        helpers helper-local helpers-this-machine \
        require-local-helper \
        print-os-pkgs print-portable-pkgs print-local-ssh-pkgs \
        print-mac-pkgs print-mac-select print-darwin-pkgs print-mac-tagged-pkgs print-mac-tagged-select mac-selection mac-check \
        print-os-local-ssh-pkgs print-portable-local-ssh-pkgs \
        lint-ci test-ci build-ci root-ci frontend-ci test-alloc-budgets print-alloc-budget-pkgs

GO ?= go
GOFUMPT ?= gofumpt
GOLANGCI_LINT ?= golangci-lint
PKG_CONFIG ?= pkg-config
# The C compiler `make helpers` needs, on every target: Zig 0.16.0, the version
# ghostty's build.zig.zon declares. A different Zig is different bytes, so
# `vtfetch zig` checks the version and refuses rather than building something
# nobody pinned. Install it (nixpkgs, brew, or ziglang.org) or pass ZIG=<path>.
ZIG ?= zig

# The Linux build targets webkit2gtk-4.1, the surface ADR-0007 decided for
# this product. Wails v3 defaults to GTK4/WebKitGTK-6.0; the `gtk3` build tag
# selects its WebKitGTK-4.1 path, which is the 4.1 surface this repo already
# ships. It keeps the same nocx-v3yw rationale as the old webkit2_41 tag: a
# build against an installed 4.1 surface rather than a default that may not
# match the distribution. When 4.1 is absent (a GTK4-only host), the tag is
# empty and v3's GTK4 default is used.
HOST_GOOS ?= $(shell $(GO) env GOOS)
WAILS_PLATFORM_TAGS := $(shell if [ "$(HOST_GOOS)" = "linux" ] && $(PKG_CONFIG) --exists webkit2gtk-4.1 2>/dev/null; then printf gtk3; fi)
GOLANGCI_BUILD_TAGS := $(if $(WAILS_PLATFORM_TAGS),--build-tags=$(WAILS_PLATFORM_TAGS))

# v3 dropped the `wails build` wrapper: the project builds with plain go
# build. Wails v2 used to run the frontend build (wails.json frontend:build);
# the repository now owns that step, because //go:embed all:frontend/dist
# requires a populated dist before the Go compiler runs.
FRONTEND_BUILD := cd frontend && npm run build

# BUILD METADATA, stamped at link time so the About page (nocx-8bbp) reads it
# out of the binary rather than out of a constant somebody has to remember to
# bump. The -X paths are documented in internal/version/version.go, which is the
# source of truth for them; the release workflow builds the same three.
#
# VERSION IS NOT SET HERE, AND THAT IS THE POINT. `internal/version.Version`
# defaults to "dev", and the updater treats that exact string as "this is a
# development build, never check for updates". A local build that stamped a
# version guessed from `git describe` would be a build that offers to replace
# itself with a release. Commit and date are honest about any build, so they
# are always stamped; pass VERSION explicitly to make a build that claims to be
# a release:
#
#   make build-release VERSION=0.3.0
#
# `git describe` is not used even then. The release number is the tag the
# workflow was triggered by, and deriving it locally would be a second answer to
# a question the release pipeline already answers.
VERSION ?=
BUILD_COMMIT := $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
BUILD_DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
VERSION_PKG := github.com/shady2k/nocx/internal/version
LDFLAGS := -X $(VERSION_PKG).Commit=$(BUILD_COMMIT) -X $(VERSION_PKG).Date=$(BUILD_DATE)
ifneq ($(VERSION),)
LDFLAGS += -X $(VERSION_PKG).Version=$(VERSION)
endif

# The remote helper's build matrix (D20): four targets, gzip-compressed
# into the artifact package's bin/ directory and embedded by
# //go:embed all:bin. The 2x2 matrix was adopted in nocx-v1ltv,
# which added the Intel macOS target.
#
# CGO_ENABLED=0 IS GONE FROM THIS TARGET (nocx-ygxjv.10): the helper links
# ghostty's libghostty-vt (ADR-0065), which is a C library, so every target now
# needs a C compiler and the archive built for it. What the zero USED to buy is
# still the requirement, and it is now bought by the choice of archive instead
# of by the absence of CGo:
#
#   * ON LINUX a helper on an unknown remote host must be static — no remote
#     glibc, no dynamic-loader surprises — and that is the `-musl` triple's to
#     give: the archive's libc is baked into its objects (the glibc pair is the
#     same size and different bytes), and only the musl build comes out with no
#     PT_INTERP and no DT_NEEDED. Measured, not assumed: the assertion is in the
#     recipe below and in third_party/libghostty-vt/scripts/verify-link.sh.
#   * ON macOS IT NEVER HELD ANYTHING (nocx-cm1ac, .internal/spikes/buildmatrix):
#     the darwin helper this target has always produced already carries
#     LC_LOAD_DYLIB for /usr/lib/libSystem.B.dylib and /usr/lib/libresolv.9.dylib,
#     because Go's own darwin runtime links them. Read it back with `otool -L`, or
#     from a Linux box with the debug/macho reader in `.internal/spikes/buildmatrix`.
#
# -linkmode=external IS REQUIRED, and Go does not choose it here. With
# CGO_ENABLED=1 the helper pulls in the cgo variants of net, os/user and
# runtime/cgo, but the program's own packages contain no `import "C"` — so
# `go build` keeps the INTERNAL linker, which cannot resolve a libc symbol and
# fails with `relocation target getaddrinfo not defined` and a pile of others
# (measured: go1.26.7, both Linux targets). Passing the flag makes Zig's linker
# resolve them, and it is not a workaround for the current state: a target's
# link mode must not be a function of whether some future package imports C,
# and nocx-ygxjv.2 adds exactly such a package.
#
# The artifacts are gitignored; a fresh checkout compiles with only the
# committed .gitignore embedded, and Artifact answers ErrArtifactsNotBuilt until
# this target has run.
#
# IT IS A PREREQUISITE OF EVERY TARGET THAT PRODUCES A RUNNABLE BINARY, and
# that changed on 2026-09-04 with ADR-0057. It used to be the release build's
# and nothing else's, on the true reasoning of the time: the artifacts served
# the REMOTE panel, so a build without them cost a developer one button they
# were not using. Since ADR-0057 there is no Tier A behind the local helper —
# a local pane IS a session on this machine's daemon — so a binary built over
# an empty artifacts directory cannot open a terminal AT ALL. It refuses every
# pane, correctly and unusably.
#
# `go build ./...` still compiles with no artifacts present, and must: the
# package embeds its own .gitignore so a bare checkout, CI's `go vet` and every
# unit test build. Compiling is not the thing that broke.
#
# The e2e suite needs them too and calls this target itself, from the stand's
# bring-up (e2e/stand.ts). It is deliberately NOT a prerequisite of ci-e2e:
# that target's whole promise is to be ci.yml's job, and ci.yml runs
# e2e/run-in-container.sh straight after a bare checkout. A prerequisite here
# bought the make target artifacts CI would not have had, and two SSH git
# specs that could only ever pass locally (nocx-eoijp).
#
# AND IT DOES NOT NEED ALL FOUR OF THEM (nocx-trkgm). The stand calls
# `helpers-this-machine` below, which is this target with HELPER_TARGETS
# narrowed to the one platform a run can ask for; this list stays the release's
# four, unchanged.
HELPER_TARGETS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
HELPER_ARTIFACT_DIR := internal/helper/deploy/artifacts/bin

# The local variant of the same artifact (nocx-50w7p.1): this machine's own
# helper, built for the host platform alone and ONLY under this tag. It is a
# directory of its own under bin/ because the artifact name is frozen as
# nocx-helper-<goos>-<goarch>.gz and the platform is the whole of it, so two
# variants of one platform cannot live side by side under one directory.
HELPER_LOCAL_DIR := $(HELPER_ARTIFACT_DIR)/local
HELPER_LOCAL_TAGS := nocx_local_ssh
HELPER_LOCAL_PLATFORM := $(HOST_GOOS)/$(shell $(GO) env GOARCH)

# WHAT `make helper-local` BUILDS, and it is a LIST because one app can run on
# more than one platform: the macOS universal bundle carries both darwin
# slices, so it must carry both darwin local variants, and the release's
# helpers job passes all three this product ships for. The default is the host,
# which is the only one a `make dev` binary can install — `go run` and `go
# build` produce the host's architecture and nothing else.
HELPER_LOCAL_TARGETS ?= $(HELPER_LOCAL_PLATFORM)

# --- the pinned libghostty-vt archives (nocx-ygxjv.10) ------------------------
#
# third_party/libghostty-vt/MANIFEST.json is the pin: the ghostty commit, the
# exact Zig, the build flags, and per target the sha256 of the archive and of
# its matched headers. Nothing here repeats a hash — `vt-archives` verifies
# against that file, and it is the only way these bytes reach the tree.
#
# `make helpers` therefore needs a pinned Zig (0.16.0, the version
# build.zig.zon declares) and the archives, which come from the GitHub release
# the manifest names (or from a local directory, with VT_ASSETS=<dir> — how the
# tamper check and a pre-publish run are exercised).
VT_MANIFEST := third_party/libghostty-vt/MANIFEST.json
VT_ROOT := build/libghostty-vt
VT_DIST := $(VT_ROOT)/dist
VT_VENDOR := $(VT_ROOT)/vendor
VT_STUBS := third_party/libghostty-vt/stubs

# Where the helper's //go:embed reads the third-party notices (see
# internal/helper/notices): a path in OUR tree, because an embed cannot escape
# the package directory. The document itself is never committed — it is a
# pinned asset like the archives — and this is the one generated file that
# lives in the tree, which is why its directory carries a .gitignore.
VT_NOTICES := internal/helper/notices/licenses/THIRD_PARTY_LICENSES.txt

# VT_SOURCE is for a pin whose commit is not published yet — the coordinator
# builds a fork branch's archives before pushing that branch. The recipe checks
# the checkout is AT the manifest's commit, so this can be a different tree on
# disk but never a different revision of one.
VT_SOURCE ?=

.PHONY: vt-archives vt-recipe-audit vt-recipe-pin vt-verify-link vt-helper-size

# Fetch-and-verify. Every job that compiles a CGo package needs this FIRST: an
# archive that is not the pinned one must stop a build, not link into it.
#
# IT ALSO STAGES THE NOTICES, and that is the second half of the same job
# rather than a target of its own: THIRD_PARTY_LICENSES is one of the assets
# the fetch verifies, and every binary that links these archives owes it. The
# helper carries its copy inside the binary (internal/helper/notices, printed
# by `nocx-helper --licenses`), so the document the fetch just verified is
# copied to the path its embed reads — same bytes, one verification.
vt-archives:
	@$(GO) run ./cmd/vtfetch fetch --manifest $(VT_MANIFEST) --root $(VT_ROOT) \
	  $(if $(VT_ASSETS),--base "$(VT_ASSETS)",)
	@VT_ROOT="$(VT_ROOT)" third_party/libghostty-vt/scripts/stage-notices.sh $(VT_NOTICES)

# TWO TARGETS, because a rebuild and a re-pin are opposite jobs and one name
# for both is a target that always "fails" — `recipe.sh` exits non-zero when
# the archives it built are not the pinned bytes, which on a rebuild is the
# NORM (measured: the differing bytes are Zig's own .zig-cache object directory
# names, which the objects embed and which source + toolchain + flags do not
# determine; the header bundles and the source tarball DO reproduce).
#
# So neither is in a gate: `-audit` reads and reports, `-pin` writes. Publishing
# is the coordinator's and is one command away; the README says which.
#
# Both also generate THIRD_PARTY_LICENSES from the archives they just built
# (nocx-ygxjv.14), because "which components are inside this archive" is a
# question only the bytes answer. A partial run (--only) skips it: the document
# covers every target, so writing one from some of them would describe a pin
# that does not exist.
vt-recipe-audit:
	@third_party/libghostty-vt/scripts/recipe.sh --out "$(VT_DIST)" \
	  $(if $(VT_SOURCE),--source "$(VT_SOURCE)",)

# Records what this build produced as the pin. That is the act of publishing a
# new set of archives, so it is explicit and its diff is read before anything
# is uploaded.
vt-recipe-pin:
	@third_party/libghostty-vt/scripts/recipe.sh --out "$(VT_DIST)" --update-manifest \
	  $(if $(VT_SOURCE),--source "$(VT_SOURCE)",)

# Prove every pinned archive links, and that the Linux ones link statically —
# the property the helper needs, asserted on the artifact rather than assumed.
vt-verify-link:
	@third_party/libghostty-vt/scripts/verify-link.sh --base "$(VT_DIST)"

# What the helper actually costs per target, and the numbers a size budget has
# to be derived from.
vt-helper-size:
	@third_party/libghostty-vt/scripts/measure-helper-size.sh

# The four helper targets, cross-compiled with the pinned Zig. The linux ones
# get -tags vtmusl, which is what selects the manifest's musl archive: the
# helper runs on a host nobody knows and must be static, and the archive's libc
# is baked into its objects. internal/emulator/ghostty's cgo constraints name
# both sides and say which build gets which.
#
# HOW EVERY HELPER ARTIFACT IS BUILT — one definition, two targets. `helpers`
# builds the four deployable platforms with NO extra tags; `helper-local`
# builds this host alone with nocx_local_ssh. `make helpers` never passes a tag
# (see helper-local below), which is what makes "forgetting a flag cannot ship
# an ssh client to a remote host" true by construction.
#
# Every property below is what makes an artifact installable on a host somebody
# else controls, and a second copy of them is how the two targets drift:
# -trimpath (no build directory inside the binary), -linkmode external against
# the pinned Zig cc, stripped, gzip -9, and the static-linkage claim CHECKED on
# each Linux artifact rather than assumed.
#
# -buildvcs=false IS ABOUT THE HELPER'S macOS IDENTITY, NOT ABOUT TIDINESS
# (nocx-vh2hr.1.7's successor, ALX-2936). Go's VCS stamp writes the commit,
# the commit time and the dirty flag into the binary, so the same helper source
# built from two different commits is two different files. On Darwin that is
# not a metadata detail: the helper's Local Network grant is keyed to its code
# identity, so every nightly that touched anything at all produced a helper
# whose CDHash and LC_UUID had changed although not one instruction of the
# helper had — measured 2026-12-05 between v0.9.3-nightly.202612042130 and
# .202612050245: identical __text, different SHA-256 and CDHash. With the
# stamp removed, the commit alone no longer changes the pre-signing binary.
# Toolchain and build inputs can still change it, and Darwin signing happens
# after this recipe. The helper reports its version from internal/version's
# linker flags. TestHelperArtifactsCarryNoPerCommitVcsStamp verifies the
# absence of per-checkout metadata (source_test.go).
#
# $(1) targets, <goos>/<goarch>, whitespace-separated
# $(2) output directory
# $(3) extra build tags: empty, or a whitespace-free list
define build_helper_artifacts
zig="$$($(GO) run ./cmd/vtfetch zig --bin "$(ZIG)" --manifest $(VT_MANIFEST))" || exit 1; \
for t in $(1); do \
  os=$${t%/*}; arch=$${t#*/}; \
  cc="$$($(GO) run ./cmd/vtfetch cc --target $$t --zig "$$zig" --manifest $(VT_MANIFEST))" || exit 1; \
  tags="$(strip $(3))"; if [ "$$os" = linux ]; then tags="$${tags:+$$tags,}vtmusl"; fi; \
  tagflag=""; [ -n "$$tags" ] && tagflag="-tags $$tags"; \
  CGO_ENABLED=1 GOOS=$$os GOARCH=$$arch CC="$$cc" \
    $(GO) build -trimpath -buildvcs=false -ldflags="-s -w -linkmode=external" $$tagflag \
    -o $(2)/nocx-helper-$$os-$$arch ./cmd/nocx-helper || exit 1; \
  case "$$os" in \
    linux) $(GO) run ./cmd/vtfetch inspect --require-static \
             $(2)/nocx-helper-$$os-$$arch >/dev/null || \
           { echo "the linux/$$arch helper is dynamically linked; it must be static on an unknown host" >&2; exit 1; } ;; \
  esac; \
  gzip -9 -f $(2)/nocx-helper-$$os-$$arch || exit 1; \
done
endef

helpers: vt-archives
	@mkdir -p $(HELPER_ARTIFACT_DIR)
	@$(call build_helper_artifacts,$(HELPER_TARGETS),$(HELPER_ARTIFACT_DIR),)
	@echo "helper artifacts: $(HELPER_ARTIFACT_DIR)/nocx-helper-{$(HELPER_TARGETS)}.gz"

# THE HELPER THIS MACHINE RUNS ITSELF (nocx-50w7p.1, nocx-50w7p.7): the
# artifact for every platform in HELPER_LOCAL_TARGETS, built with the ssh
# client in it, into the embed's second directory (bin/local/, which has its
# own //go:embed and its own source —
# internal/helper/deploy/artifacts/source_local.go).
#
# It is the ONLY make target that passes nocx_local_ssh, and `helpers` must
# never pass it: that tag decides whether a helper can dial ssh at all, and the
# deployed artifact reaches hosts nobody here controls. Two targets, two tags,
# one definition of how an artifact is built (build_helper_artifacts).
#
# IT IS NOT OPTIONAL (nocx-50w7p.7). This machine's helper is the route every
# local pane takes (ADR-0057) and internal/helper/local no longer falls back to
# the deployable artifact, so a build that did not run this target ships an app
# that cannot open a terminal at all. That is why every target that produces a
# runnable binary depends on `require-local-helper` below and not on this one:
# building the variant and CHECKING the binary really embeds it are two acts,
# and only the second one fails when the artifact lands somewhere //go:embed
# does not read.
helper-local: vt-archives
	@mkdir -p $(HELPER_LOCAL_DIR)
	@$(call build_helper_artifacts,$(HELPER_LOCAL_TARGETS),$(HELPER_LOCAL_DIR),$(HELPER_LOCAL_TAGS))
	@for t in $(HELPER_LOCAL_TARGETS); do \
	  echo "local helper artifact: $(HELPER_LOCAL_DIR)/nocx-helper-$${t%/*}-$${t#*/}.gz"; \
	done

# THE BUILD-TIME GATE, and the reason a target that ships or runs the app
# depends on THIS rather than on helper-local: the local variant for every
# platform the build can run on must be IN THE EMBED, not merely built. The
# difference is not pedantic — an artifact written where //go:embed does not
# read it leaves a binary that compiles cleanly and installs no helper, which is
# exactly the failure the release workflow's own embeds-a-helper gate exists for
# (nocx-mchgh). It is a test rather than a file listing for the same reason that
# one is.
#
# NOCX_REQUIRE_LOCAL_ARTIFACTS carries the platform list, so the gate asserts
# the platforms THIS build ships — both darwin slices for a universal bundle —
# rather than whatever happens to be on disk.
require-local-helper: helper-local
	@NOCX_REQUIRE_LOCAL_ARTIFACTS="$(HELPER_LOCAL_TARGETS)" \
	  $(GO) test ./internal/helper/deploy/artifacts -count=1

# WHAT A RUN ON THIS MACHINE NEEDS FROM THE DEPLOYABLE SET (nocx-trkgm).
#
# `helpers` builds the four platforms this product SHIPS for. A run needs ONE,
# and it is this machine's — because the platform is what the far host answers,
# not what we guess: deploy.Probe reads `uname -s -m` over the connection
# (internal/helper/deploy/platform.go) and every SSH target the e2e suite
# reaches is cmd/e2e-sshd on loopback, so the artifact a run asks for is the
# container's own platform, the same one `helper-local` builds.
#
# The four-target matrix cost 3 minutes of the e2e job's setup in CI (measured
# 2026-09-17, run 35205572891: 09:54:14 → 09:57:18 for the helper artifacts,
# the local helper and nocx-server together, against a cold Go cache). Three of
# those four compiles could not be asked for by any spec in the suite. The
# darwin pair keeps its exerciser — the release's own helpers job builds all
# four on ubuntu-latest (release.yml), which is where the committed .tbd stubs
# are exercised — and it is deliberately not this target's business.
#
# THE PLATFORM IS NOT WRITTEN DOWN HERE. HELPER_LOCAL_PLATFORM is the one
# statement of "which machine this is", and a target-specific variable is how
# the deployable list is narrowed for this target and its prerequisites without
# moving HELPER_TARGETS for `helpers` itself — the same override the release
# passes on the command line for HELPER_LOCAL_TARGETS.
helpers-this-machine: HELPER_TARGETS := $(HELPER_LOCAL_PLATFORM)
helpers-this-machine: helpers require-local-helper

# Only desktop builds need the patched, version-pinned Wails workspace.
WAILS_GO = workspace=$$(scripts/wails-native-drop/prepare.sh) && GOWORK="$$workspace" $(GO)

all: lint test build

# A local build is a DEVELOPMENT build: it resolves the nocx-dev profile, so it
# cannot read or clobber the documents an installed nocx owns
# (internal/storage/appdir.go). Use build-release to produce the shipped
# artefact; CI does that from a tag.
build: build-server
	$(FRONTEND_BUILD)
	$(WAILS_GO) build $(if $(WAILS_PLATFORM_TAGS),-tags "$(WAILS_PLATFORM_TAGS)") -ldflags "$(LDFLAGS)" -o build/bin/nocx .

# The coordinator, built BESIDE the application binary and never instead of
# it. Both bundles put the two in one directory — nocx.app/Contents/MacOS on
# macOS, AppDir/usr/bin inside the AppImage — and internal/update/serverbin's
# SiblingPath is that fact stated once, so a local `make build` has to
# reproduce the layout or the launcher cannot be exercised outside a release.
#
# No wails tags: the coordinator has no window, GTK or WebKit. Darwin needs
# libSystem through cgo for the helper's disclaimed posix_spawn; Linux keeps
# the pure-Go coordinator. cgo does not add a dependency on the desktop shell.
SERVER_CGO := $(if $(filter darwin,$(HOST_GOOS)),1,0)
# Same -ldflags as the app, because a pair that cannot report one version is
# the defect the update health check exists to catch.
#
# require-local-helper and not helper-local: this binary embeds BOTH artifact
# directories, and since the local install stopped falling back to the
# deployable artifact (nocx-50w7p.7) a coordinator built without the second one
# serves no pane at all. The gate is what makes that a build failure here
# rather than a refusal at the first window.
build-server: helpers require-local-helper
	CGO_ENABLED=$(SERVER_CGO) $(GO) build -ldflags "$(LDFLAGS)" -o build/bin/nocx-server ./cmd/nocx-server

# The shipped artefact. `-tags release` is what selects the real profile
# directory, and it is deliberately the side that needs the flag: a build made
# without it costs a developer an empty profile, never a user their data.
# `production` is v3's tag for production build semantics (devtools off).
# `helpers` is a prerequisite because the shipped binary embeds the
# cross-compiled helper artefacts; without them Artifact answers
# ErrArtifactsNotBuilt and the remote panel has nothing to install. Its
# host-local companion is a prerequisite for a stronger reason: the local
# install no longer falls back (nocx-50w7p.7), so an app built without it
# installs no helper and every pane refuses. Both are gated, not merely built
# — see require-local-helper.
#
# The coordinator is built here too, and with `release` and nothing else:
# that tag is what selects the shipped profile directory (appdir.go), and a
# coordinator resolving nocx-dev while the app resolved nocx would hold a
# different vault and a different settings document from the window attached
# to it. It is NOT built through build-server, which is the development
# build of the same binary.
build-release: helpers require-local-helper
	$(FRONTEND_BUILD)
	$(WAILS_GO) build -tags "$(strip release production $(WAILS_PLATFORM_TAGS))" -ldflags "$(LDFLAGS)" -o build/bin/nocx .
	CGO_ENABLED=$(SERVER_CGO) $(GO) build -tags release -ldflags "$(LDFLAGS)" -o build/bin/nocx-server ./cmd/nocx-server

# A local dev loop: build the embedded frontend and run the app with the dev
# profile. `wails dev` used to provide a hot-reloading asset server; v3 has
# no dev CLI without a Taskfile, and replicating the watcher is not worth
# inventing one for — the dev-web target is the iteration path for frontend
# work, this target is for exercising the real shell.
#
# Both artifact directories, host platform, gated: a dev binary that cannot
# install its own helper is a dev loop where no terminal opens. The deployable
# one for the host platform only (nocx-cq0wa) — `make helpers` builds the
# release's four when a remote host of another platform needs one.
dev: helpers-this-machine
	$(FRONTEND_BUILD)
	$(WAILS_GO) run -tags "$(strip $(WAILS_PLATFORM_TAGS))" .


# The same app in an ordinary browser instead of the Wails webview: backend
# (cmd/nocx-server, real PTY) plus vite with the Wails bindings shimmed. Needs
# no display, no GTK — forward both ports over SSH and open
# http://localhost:5180. NOCX_WEB_PORT=5180 pins vite, off `npm run dev` and
# the e2e suite (5173) and off `wails dev` (34115). The backend's port is the
# OS's to choose and changes every restart; the script prints the forward
# command with the real number in it.
dev-web:
	./scripts/dev-web.sh

lint:
	$(GOLANGCI_LINT) run $(if $(WAILS_PLATFORM_TAGS),--build-tags "$(WAILS_PLATFORM_TAGS)") ./...

format:
	$(GOFUMPT) -l -w .

test:
	$(GO) test -v -race -count=1 -tags "$(FRAMECHECK_TEST_TAGS)" ./...
	@echo "=== go test -tags release (the shipped profile directory) ==="
	$(GO) test -race -count=1 -tags release ./internal/storage/...


# Conformance against the real ssh binary. Skipped by the ordinary suite on
# purpose: it needs an ssh on PATH and reads a config it writes itself, so it
# would fail for anyone without one. It is the ONLY check that proves nocx and
# OpenSSH agree — including on Match, the directive whose mishandling forced
# ADR-0015 — so it has a target rather than living behind an env var nobody
# knows about. Run it when the ssh -G parsing or the resolver changes.
conformance:
	NOCX_TEST_SSH_G=1 $(GO) test -v -count=1 -run Conformance ./internal/ssh/...

clean:
	$(GO) clean -cache
	rm -rf build/

# Everything a fresh clone needs, in one command. Safe to re-run.
#
# The issue database no longer needs bootstrapping: `.beads/issues.jsonl` is a
# tracked file, so the clone already has the backlog and `br` builds its SQLite
# from it on the first command. What a clone can still lack is `br` itself —
# git carries the data, not the tool — and then `connect` refuses, naming it.
init: connect
	@echo "=== e2e dependencies ==="
	npm ci
	@echo "=== frontend dependencies ==="
	cd frontend && npm ci
	@echo ""
	@echo "Ready. Run 'make dev' to start the app, 'br ready' for the backlog."

# Connect this clone: the hooks, the backlog import and a check of every local
# input a hook reads, failing with everything missing rather than connecting
# half. The one command a fresh clone needs before its first commit.
connect:
	@sh scripts/connect-clone.sh

# `ci` is the HOST-SIDE half of CI: the `backend` job (macos-latest) plus the
# host's copy of the `frontend` job. It is the fast gate, and it is deliberately
# NOT the whole matrix — read `ci-full` below before you treat a green `ci` as a
# green run.
#
# ci.yml's header used to claim this target "mirrors the same set of checks so
# green is identical locally and in CI". It did not, and every gap had already
# produced a red run from a gate that had just reported green:
#
#   backend-linux (both keyring variants)  scripts/ci-linux.sh   (nocx-cn86)
#   e2e                                    e2e/run-in-container.sh
#   frontend on the runner's node 24       scripts/ci-frontend.sh
#   the repo-root gates and spec coverage  scripts/ci-frontend.sh (nocx-z9s9.8)
#   go test -tags release ./internal/storage/...   added below
#
# `ci-full` runs all of them, each in the environment its job runs in.
ci: lint-ci test-ci build-ci root-ci frontend-ci
	@echo ""
	@echo "=== host-side gates green ==="
	@echo "NOT covered by this target: backend-linux, e2e, and the frontend job"
	@echo "on the runner's node — those are the other three of 'make ci-full'."
	@# And, on a host with no bash 3.2, the package test-ci said it was not the
	@# place for. Asked again here rather than remembered from test-ci, because
	@# the summary of a gate is the line people read and a deferral that
	@# scrolled past is a deferral nobody saw.
	@./scripts/have-bash32.sh >/dev/null 2>&1 || \
	  echo "Nor ./$(BASH32_PKG)/... — no GNU bash 3.2 here; 'make ci-backend' runs it."

# Every CI job, each through the runner it actually runs on. The containerized
# targets are byte-for-byte their CI counterparts; `ci` is the macOS-only part,
# which is the one job that cannot be containerized because macos-latest is the
# target OS (see ci.yml's runner decision).
#
#   ci + ci-mac               ci.yml `ci-mac`     (macOS, native)
#   ci-backend                ci.yml `ci-backend`
#   ci-linux                  ci.yml `ci-linux`
#   ci-frontend               ci.yml `ci-frontend`
#   ci-e2e                    ci.yml `ci-e2e`
#
# CI-BACKEND IS IN THIS LIST, and its absence is what made this target lie.
# 9527464 narrowed `ci-linux` from "the backend-linux job" to "the eight
# OS-specific packages" and moved the portable suite into the new `ci-backend`
# — but left this line alone. The name survived the change of meaning, so the
# composite went on reading as correct while running none of the portable Go
# suite on Linux at all. Every target it invoked was green, which is exactly
# how a gate that does not run a job reports that the job passed — the defect
# ci-full exists to prevent (nocx-cn86, nocx-1e7x, nocx-aruz).
#
# ci-os-split runs FIRST and costs seconds: it re-derives the OS package list
# from the build constraints, so the partition below cannot drift silently
# into dropping a package from both halves. ci-local-ssh-split runs beside it
# for the other constraint the suite is partitioned by — the packages that
# exist only under nocx_local_ssh, whose tagged tests ran in no job at all
# before nocx-xk1di.
#
# ci-mac IS in this list now. It used to be excluded on the grounds that no CI
# job corresponded to it — macos-latest ran the whole suite as `backend` — and
# that is no longer true: ci.yml's ci-mac job runs exactly this target's test
# step (the macOS-only selection, nocx-ouru5.1.13), so leaving it out would
# reopen exactly the hole nocx-aruz was about. The keychain caveat stands and is
# stated by the target itself; it applied to `make ci` all along, which has
# always run the Darwin suite.
#
# `ci` stays here for ci.yml's ci-mac job MINUS its test step: gofumpt,
# golangci-lint and the build, which must run on Darwin to see the
# darwin-tagged files at all, plus the host's copy of the frontend gates. Its
# own `go test ./...` is a superset of what the job runs and is left as it is —
# a local gate running more than CI costs minutes, never a hole.
#
# Order is cheapest-first: the drift check in seconds, the host gates next,
# the Linux containers in minutes, e2e last because it is the longest.
ci-full: ci-os-split ci-local-ssh-split ci ci-mac ci-backend ci-linux ci-frontend ci-e2e
	@echo ""
	@echo "=== every CI job green locally ==="

# --- the five jobs ------------------------------------------------------
#
# ci-backend  the portable Go suite            Linux container
# ci-linux    the Linux-only packages          Linux container
# ci-mac      the macOS-only packages          NATIVE, run by hand
# ci-frontend node 24                          container
# ci-e2e      playwright                       container
#
# A package is OS-SPECIFIC when its non-test source carries a build
# constraint — mechanical, checkable, and `make ci-os-split` re-derives the
# list and fails if this one has drifted. internal/pty is the one entry not
# derived that way: its source is portable (creack/pty) and its BEHAVIOUR is
# the platform's, which is why it hangs on a macOS workstation while green on
# the runner (nocx-58gq).
#
# ci-backend and ci-linux partition ./... exactly — nothing is dropped by the
# split and nothing is run twice. The point of splitting them is that a red
# run says whether portable behaviour broke or platform behaviour did, which
# one job answering for both could never say.
#
# The keyring matrix rides with ci-linux and NOT with the OS split, because it
# is a fixture dimension rather than a platform one: internal/vault/system is
# the Secret Service binding and lives in the OS set, but portable packages
# read through it too, so both variants run over the whole partition.
# internal/app and internal/ssh/mux joined on 2026-08-21 (nocx-m8jwn.4), and
# ci-os-split is what noticed rather than anybody remembering. The typed-`ssh`
# wrapper gave each of them a `unix` / `!unix` pair — the multiplex socket's
# SCM_RIGHTS descriptor passing, and the probes that decide a refusal class —
# and a package with a platform split that stays in the portable set has its
# `!unix` half compiled by nothing at all.
#
# internal/git joined on 2026-11-06, noticed by ci-os-split on the merged
# ADR-8eej3e66 tree in exactly the same way (nocx-3an1s.2.4). A checkout's
# failure domain is its mount's device id (git.CheckoutIdentity), so the
# package grew identity_unix.go / identity_other.go; the split moves the
# package, and with it its tests, from the portable job to the OS one. That is
# the whole edit: one list owns both partitions, so no test command names it
# a second time.
#
# internal/filesystem/local joined beside it for the same reason, from the
# same integration (nocx-3an1s.2.3): a local binding asks the kernel's mount
# table which device a path belongs to, and that question has one answer per
# platform (mounts_darwin.go / mounts_linux.go). A provider that can say
# neither still gets a domain of its own, but the reading is the OS's.
# internal/harness and its harnesstest joined with the agent harness
# (nocx-a62cl.14): a session watches its agent's exit and process group
# through the kernel (lifecycle_linux.go waitid, lifecycle_darwin.go kqueue),
# and the conformance suite reads process state the same per-platform way.
# internal/filesystem/hostsvc joined with the fs service it serves through
# internal/filesystem/local (nocx-oalo1.12.2): a read's identity is its
# descriptor's dev:ino, which only a unix kernel numbers — identity_unix.go,
# and identity_other.go answering emptiness rather than an identity. ci-os-split
# noticed it, as it noticed internal/git above.
OS_PKG_DIRS := cmd/check-helper-signature cmd/e2e-sshd cmd/nocx-helper cmd/nocx-server internal/apicoll internal/app internal/contentkey \
               internal/coordinator internal/desktopdialog internal/desktopidentity \
               internal/filesystem/local internal/filesystem/hostsvc internal/fsatomic \
               internal/git \
               internal/helper/deploy internal/helper/endpoint internal/helper/fishchannel internal/helper/local \
               internal/helper/session internal/lifecyclechannel \
               internal/loginshell internal/nativeports internal/procwatch \
               internal/pty internal/reveal internal/ssh internal/ssh/mux \
               internal/storage internal/sudoask internal/update internal/vault/system \
               internal/peerpin internal/monoclock internal/emulator/ghostty/ghosttytest \
               internal/harness internal/harness/harnesstest internal/wakesource internal/helper/notices
# One list owns both partitions; a second hand-kept regex can silently leave a
# new OS package in the portable set even after OS_PKG_DIRS is corrected.
os_pkg_empty :=
os_pkg_space := $(os_pkg_empty) $(os_pkg_empty)
OS_PKG_RE := ($(subst $(os_pkg_space),|,$(strip $(OS_PKG_DIRS))))

# internal/claudeconformance cannot run in CI: no runner can carry an
# authenticated vendor CLI, and a `t.Fatal` is the honest result when it is
# absent. Keep it out of the portable package set at the derivation rather than
# re-spelling this exclusion in each Linux caller. This also excludes the
# package's bash-only launch-cleanup proof; the host conformance gate runs it
# alongside the live vendor checks.
#
# It also runs in a PASS OF ITS OWN in test-ci, after everything else, and that
# is not tidiness. `go test` runs packages concurrently, and this package's two
# external waits — a 90-second bound on a live vendor CLI, and a probe that
# expects a SIGTERM'd bash to exit within ten seconds — lost that race against
# internal/app on a six-core host: 119.890s and two failures beside it,
# 16.823s and green alone, with the same binary and the same commit (nocx-nj9ab).
# Widening either bound was the alternative and it is the wrong one: ten seconds
# to die after SIGTERM is already a defect worth reporting, and the 90-second
# bound only earns its keep if it means the vendor has actually hung.
#
# Splitting the pass also closed a hole beside it. test-ci built its package
# list as the literal "./..." on a host that has GNU bash 3.2, and both
# exclusions below are `grep -v` over that list — which removes nothing from a
# single "./..." token. So on such a host the conformance package was never
# actually excluded when Claude Code was absent, and the run failed with
# "Claude Code is not installed" under a banner that had just said it would not
# be run. The list is now always enumerated by `go list`, so a filter filters.
CLAUDE_CONFORMANCE_PKG := internal/claudeconformance
PORTABLE_EXEMPT_RE := (internal/claudeconformance)
OS_PKGS := $(addprefix ./,$(addsuffix /...,$(OS_PKG_DIRS)))

# --- the tests macOS ALONE can run (nocx-ouru5.1.13) -------------------------
#
# THE OWNER'S RULE, 2026-11-09: "the macOS CI job holds ONLY the tests that
# cannot run without a Mac". The split above is per PACKAGE, so every package
# with one platform file ran its whole test set on the Mac as well as on Linux —
# internal/app, internal/coordinator, internal/helper/session and the rest,
# 502 s of tests plus 545 s of the tagged pass plus 278 s of lint on run
# 42580971662, for a job that is 31 minutes long.
#
# THE SELECTION IS PER TEST, AND IT IS DERIVED. scripts/mac-only-tests.mjs
# classifies every test file in OS_PKG_DIRS from its build constraint: a file
# behind `//go:build darwin` (or named `_darwin_test.go`) is the Mac's, and one
# explicit list in that script names the few tests whose subject is macOS while
# their file compiles on both — each one checked to declare itself, with a
# `runtime.GOOS != "darwin"` guard and a skip. Everything else in the set is
# Linux's, where it already runs: ci-linux's package set IS OS_PKG_DIRS, so
# nothing had to be moved to the Linux side for the OS packages, only named
# there (`-skip`) and handed over for the one pass that was Mac-only (the
# release-tag one, below).
#
# WHAT THE MAC RUNS, AND WHAT LINUX KEEPS. print-mac-select is what ci-mac
# passes to `-run`. The Linux job passes NO selection at all: it runs the whole
# OS set, because a test that reaches a platform seam exercises the LINUX
# implementation there — and Linux ships too — so skipping it would lose the
# linux half of the very code the seam exists for. What Linux cannot run is the
# darwin-only TEST files, which the compiler already excludes.
#
# `make ci-os-split` still proves the selection is honest: every darwin-only
# test file in the tree is inside OS_PKG_DIRS, every selected test is
# darwin-only, reachability-selected (the committed file, re-derived by ci-mac)
# or listed, every listed name exists and proves itself, and every selected name
# is unique across the set so one anchored regexp cannot select somebody else's
# test.
MAC_TESTS := node scripts/mac-only-tests.mjs
# The reachability half (review round 2): the tests whose code under test is a
# darwin IMPLEMENTATION, derived by cmd/mactests from the call graph and
# committed, because only a Mac can build the darwin files it needs to see.
# THE SELECTION IS DERIVED WHERE IT IS USED (review of PR #776, round 4). It used
# to be committed, and the macOS job re-derived it and compared: the two differed,
# because the graph is the HOST build's (this VM's linux one here), and nothing on
# this box can produce a native darwin answer to compare with. Two CI rounds died
# on that comparison before it could be diagnosed from a log that printed no
# difference. So the Mac DERIVES what it runs, in the job, and the file is build
# output (gitignored), never a committed copy of a platform's answer.
MAC_REACHED := build/mac-only-tests.txt
# THE TAGGED HALF, derived by its own analysis (review of PR #776): nocx_local_ssh
# decides which files exist, so a tagged test can reach a darwin implementation
# that an untagged test cannot — and the tagged pass on the Mac is where such a
# test runs. Its own committed file, its own two tags, its own package set.
MAC_REACHED_TAGGED := build/mac-only-tests-tagged.txt
MAC_TAGGED_TAGS := gtk3,nocx_local_ssh,nocx_framecheck
MAC_GO := $(GO) run ./cmd/mactests

# DERIVE WHAT THE MAC RUNS, IN THE JOB THAT RUNS IT (review of PR #776, round
# 4). Two files, untagged and tagged, under build/ — build output, not a
# committed copy: the analysis is the host build's, and only a Mac's host build
# answers for a Mac. ci-mac runs this before its tests; `make ci-os-split` then
# validates what it produced.
# THE TWO COMMANDS, AS TEXT, so `ci-mac` can run the same derivation without
# recursing into make: a recipe line that mentions $(MAKE) is treated as
# RECURSIVE and RUN even under `-n`, which is how a dry run once built a
# container image (see PORTABLE_PKGS_CMD's own note). `make -n ci-mac` must stay
# a dry run.
MAC_SELECTION_CMD = mkdir -p $(dir $(MAC_REACHED)) && $(MAC_GO) --write $(MAC_REACHED) $(OS_PKG_DIRS) && $(MAC_GO) --tags $(MAC_TAGGED_TAGS) --write $(MAC_REACHED_TAGGED) $(LOCAL_SSH_PKG_DIRS)
MAC_CHECK_CMD = $(MAC_GO) --check $(MAC_REACHED) $(OS_PKG_DIRS) && $(MAC_GO) --tags $(MAC_TAGGED_TAGS) --check $(MAC_REACHED_TAGGED) $(LOCAL_SSH_PKG_DIRS)

mac-selection:
	@$(MAC_SELECTION_CMD)

# DOES THE FILE THE TESTS WILL READ MATCH A FRESH DERIVATION? It is never a
# comparison against another machine's answer — the derivation happens in the job
# — but build/ PERSISTS between runs on a workstation, so a file from a previous
# tree revision, or one edited by hand, is a real hazard. This re-derives and
# names every test it would add and remove (`cmd/mactests --check`). ci-mac runs
# it immediately after `mac-selection`, exactly as the job does: generate, then
# verify, never the other way round.
mac-check:
	@$(MAC_CHECK_CMD)

print-mac-pkgs:
	@$(MAC_TESTS) pkgs $(OS_PKG_DIRS)

print-mac-select:
	@$(MAC_TESTS) select $(OS_PKG_DIRS)

# The tagged pass's own two answers: the packages holding a tagged macOS-only
# test, and the anchored selection over them. `$^` when there are none, because
# an empty `-run` matches every test in the set.
print-mac-tagged-pkgs:
	@$(MAC_TESTS) tagged-pkgs $(OS_PKG_DIRS) --tagged $(LOCAL_SSH_PKG_DIRS)

print-mac-tagged-select:
	@$(MAC_TESTS) tagged-select $(OS_PKG_DIRS) --tagged $(LOCAL_SSH_PKG_DIRS)

# The mac LINT's set (nacx-ouru5.1.13): every package carrying a darwin file,
# and only those. golangci-lint analyses packages, so a package in this list is
# read whole — but the files the Linux lint cannot see are exactly the darwin
# ones, and every other package is linted on Linux, where it is cheaper.
print-darwin-pkgs:
	@$(MAC_TESTS) darwin-pkgs


# --- the tests that exist only under nocx_local_ssh (nocx-xk1di) -------------
#
# THE GAP THIS CLOSES. The product ships its helper in two variants
# (nocx-50w7p.1): the deployable artifact, built with NO tags, and this
# machine's own — the same sources with nocx_local_ssh, which `make helper-local`
# builds and a running app installs for itself. Everything that dials ssh lives
# in the second: internal/helper/sshsvc and internal/helper/sshdial are files
# that exist only under the tag, and internal/helper/session's spawn_ssh,
# cmd/nocx-helper's client half and internal/app's acceptance test are the same
# tag applied to packages that exist either way.
#
# Every Go target in this file passed `-tags gtk3` and nothing else, so that
# half of the repository was compiled and tested by NOTHING — and not merely by
# omission: a package whose Go files all carry the tag does not appear in
# `go list ./...` at all, so it sat outside every package set the OS/portable
# split hands to go test. The dead-code ratchet already adds the tag, for its
# own reason (.githooks/check-deadcode.mjs: without it, every symbol whose
# caller is the ssh service reads as unreachable). The tests did not.
#
# WHY AN ADDITIONAL PASS RATHER THAN THE TAG ON THE EXISTING ONE. Adding
# nocx_local_ssh to the run already there would DELETE the untagged build from
# CI instead of extending it: cmd/nocx-helper/sshclient_absent.go and its paired
# sshservice_absent_test.go carry `!nocx_local_ssh`, and they are the assertion
# that the artifact written to a host nobody here controls registers no ssh
# service at all — the property plan §1 rests on, and the one a forgotten flag
# would break. So the untagged run stays exactly as it is and this is a second
# pass, scoped to the packages where a tagged file exists: those are the only
# ones the tag can change, and running ./... twice would pay for the whole suite
# a second time for nothing.
#
# What the untagged pass still proves, from two sides: cmd/nocx-helper's
# absent-file test asserts the refusal a build with no client answers with, and
# internal/helper/deploy/dependency_test.go asks `go list` for the real
# dependency graph under each tag set — reaching no golang.org/x/crypto/ssh
# without the tag, and reaching it with one. deploy/ is deliberately NOT in the
# list below: it carries no tagged file, and its contract is the artifact
# `make helpers` produces.
#
# The tagged pass re-runs the untagged tests of internal/app and
# internal/helper/session too, because Go has no per-file test selection and
# both packages hold tagged and untagged tests together. That is the cost of
# package-level scoping, and it is the honest one: filtering by test name would
# be a list that goes stale silently the first time a tagged test is added.
#
# THE HALVES. A tagged package is owned by the job that owns the package, by the
# rule the suite already uses (ci-os-split): internal/app and
# internal/helper/session are in OS_PKG_DIRS and so run in ci-mac and ci-linux,
# while the rest are portable and run in ci-backend. The print targets below hand
# each job its own half, and ci-local-ssh-split re-derives the whole set from the
# build constraints, so this list cannot drift into a package whose tagged tests
# then run nowhere — which is the defect being fixed.
#
# WHICH TARGETS TAKE THE PASS, and which deliberately do not. Every target that
# stands for a CI job does: `test-ci` and `lint-ci` (what `make ci` runs), the
# two local runners (scripts/ci-linux.sh, .githooks/containerized-tests.sh), and
# every test step plus the Lint step in ci.yml — one step in ci-mac, and both
# keyring legs in each of ci-backend and ci-linux. The release-tag storage run is
# the one test step with no tagged counterpart, because internal/storage carries
# no file behind the tag.
#
# `make test` and `make lint` stay single-pass on purpose: they are the raw
# conveniences (one `go test ./...`, one `golangci-lint run ./...`), they stand
# for no job, and the tagged pass costs a measured 221 s on internal/app — not a
# price for a target somebody types by hand.
#
# internal/ssh joined the list with nocx-50w7p.5, and it is the one entry that is
# not a helper package: it is the COORDINATOR's own package, split in place
# because the dial half cannot move out (internal/ssh/helper_seams.go forbids
# handing a *gossh.ClientConfig or a gossh.HostKeyCallback across). Its untagged
# half is what cmd/nocx-server links — resolution, credential binding, the
# known_hosts decision — and its tagged half is the pool and the dial, which the
# local helper links and the coordinator never does. So it must run in BOTH
# passes: without the tag its untagged tests (resolution, host keys, the key
# queue) are the coordinator's own, and with it the dial tests, which would
# otherwise run in no job at all.
LOCAL_SSH_TAG := nocx_local_ssh
LOCAL_SSH_RE := ^//go:build.*nocx_local_ssh
LOCAL_SSH_PKG_DIRS := cmd/nocx-helper internal/app internal/helper/client internal/helper/session \
                      internal/helper/notices internal/helper/sshconn \
                      internal/helper/sshdial internal/helper/sshsvc \
                      internal/helper/tunnelchan internal/ssh internal/wakesource
LOCAL_SSH_PKGS := $(addprefix ./,$(addsuffix /...,$(LOCAL_SSH_PKG_DIRS)))
LOCAL_SSH_OS_PKGS := $(addprefix ./,$(addsuffix /...,$(filter $(OS_PKG_DIRS),$(LOCAL_SSH_PKG_DIRS))))
LOCAL_SSH_PORTABLE_PKGS := $(filter-out $(LOCAL_SSH_OS_PKGS),$(LOCAL_SSH_PKGS))

# The tag list every tagged pass passes, spelled once so a test pass and a lint
# pass cannot disagree about what "the tagged build" is. Comma-joined: that is
# the form `go help build` documents, and the form .githooks/check-deadcode.mjs
# derives its own with. gtk3 is in it only where this host needs it
# (WAILS_PLATFORM_TAGS); `comma` is the make idiom for a separator that cannot
# be written literally inside a function call.
comma := ,
LOCAL_SSH_TAGS := $(LOCAL_SSH_TAG)$(if $(WAILS_PLATFORM_TAGS),$(comma)$(WAILS_PLATFORM_TAGS))

# The Go test passes' tag list: the host's own tags plus nocx_framecheck, the
# test-only detector for ADR-0077's contract (internal/content/framecheck_on.go:
# a store call on a lifecycle frame's own goroutine without the frame's context
# fails at once instead of waiting on the connection the frame holds). Never
# a build tag: the shipped binary has none of it.
FRAMECHECK_TEST_TAGS := nocx_framecheck$(if $(WAILS_PLATFORM_TAGS),$(comma)$(WAILS_PLATFORM_TAGS))

# golangci-lint's type-checker IS the Go compiler: without the tag it does not
# see a file that lives behind one, and the packages below are exactly those
# whose files do. The lint pass gets the same composition the test pass does.
GOLANGCI_LOCAL_SSH_TAGS := --build-tags=$(LOCAL_SSH_TAGS)

# --- THE MEMORY BOUND ON THE HEAVY LEGS (nocx-n7yrq) -------------------------
#
# AGENTS.md makes the coordinator run `make ci-full` on the merged tree, once,
# before pushing to `main`. On this VM it could not: the legs below were killed
# for memory on a 12 GB box shared with other agents, so CI became the first
# place a merge was ever checked. The kill is the kernel's GLOBAL OOM killer
# (`oom-kill:constraint=CONSTRAINT_NONE ... global_oom`), not a cgroup limit and
# not a limit of the tool's own: docker here has no memcg cap, so every leg's
# peak is charged to the host.
#
# WHAT WAS MEASURED, 2026-10-05, worktree w-n7yrq at 7e6004254, `golangci-lint
# run --build-tags=gtk3 ./...` against a COLD cache (a warm one finishes in
# seconds and proves nothing about the peak):
#
#   default (GOGC=100, concurrency=GOMAXPROCS=6)   31.6s   3407 MB
#   GOGC=50                                       74.9s*  2056 MB   (*concurrency=2)
#   GOGC=50 GOMEMLIMIT=1500MiB, default concurrency  43.6s   1713 MB
#   GOGC=50 GOMEMLIMIT=1500MiB, concurrency=1     161.2s   1382 MB
#
# So the lever is the GARBAGE COLLECTOR's, not the worker count: concurrency
# alone bought 8% and cost 85% more wall time, while GOGC+GOMEMLIMIT halved the
# peak for 38% more wall time. GOMEMLIMIT is a SOFT limit (the Go runtime GCs
# harder as the heap approaches it rather than failing), so a linter whose live
# heap genuinely needs more slows down instead of dying — which is why this is
# the bound chosen over `--concurrency=1`, and why no linter is dropped, no
# package narrowed and no file skipped: the same `run ./...` still happens.
#
# `-p` IS THE SAME BOUND FOR THE TEST PASSES, and it is a MEMORY bound rather
# than the timing cap AGENTS.md refuses. `go test` runs one test BINARY per
# package and defaults to GOMAXPROCS of them at once; a race-instrumented
# binary of internal/notify measured 3.3 GB on its own, so six at once is where
# the merged-tree gate died. `-p` changes how many run at once, never which
# tests run — and a test that depends on how many packages run beside it is
# broken on a fast machine too, which is the rule AGENTS.md already states.
GOLANGCI_GOGC ?= 50
GOLANGCI_GOMEMLIMIT ?= 1500MiB
GO_TEST_P ?= 2

# BOTH keyring variants here too, and the comment above already said so —
# "both variants run over the whole partition" — while the recipe passed
# --no-keyring and ran the portable half once. CI's backend-linux runs
# `go test ./...` in each variant, so a portable package that reads through
# the Secret Service binding is exercised there with a keyring present and was
# not exercised that way here. The two halves are a PLATFORM split; the
# keyring is a fixture dimension that crosses both (nocx-aruz).
ci-backend:
	@echo "=== ci-backend: the portable half of ci.yml's backend-linux job ==="
	NOCX_LOCAL_SSH_PKGS='$(LOCAL_SSH_PORTABLE_PKGS)' \
	NOCX_ALLOC_BUDGET_PKGS='$(ALLOC_BUDGET_PKGS)' \
	NOCX_CI_TEST_P='$(GO_TEST_P)' \
	  ./scripts/ci-linux.sh -- $$($(PORTABLE_PKGS_CMD))

# THE ALLOCATION BUDGETS RUN WITHOUT -race (nocx-zg3k3.5.8). Every other Go pass
# here and in ci.yml runs -race, and the race detector instruments and adds
# allocations: the pump's window reads 8.3-8.7 MB/MiB under it against 5.56
# MB/MiB without (measured 2026-09-30), past a 7 MB budget that holds the
# shipped path. So each budget test skips itself under -race
# (budget_race_on_test.go, one per package) and is gated here instead: every
# *StaysWithinItsBudget test of the ingest budget, in the packages that hold
# one. The tags are the helper session's (it builds only with the ssh client
# linked in); ci.yml's ci-backend job and scripts/ci-linux.sh run this same
# list and pattern.
ALLOC_BUDGET_PKGS := ./internal/sessionruntime ./internal/helper/session
ALLOC_BUDGET_RUN := StaysWithinItsBudget$$
ALLOC_BUDGET_TAGS := gtk3,$(LOCAL_SSH_TAG)

print-alloc-budget-pkgs:
	@echo $(ALLOC_BUDGET_PKGS)

test-alloc-budgets:
	@echo "=== go test (no -race): the allocation budgets ==="
	$(GO) test -count=1 -v -tags '$(ALLOC_BUDGET_TAGS)' -run '$(ALLOC_BUDGET_RUN)' $(ALLOC_BUDGET_PKGS)

ci-linux:
	@echo "=== ci-linux: the OS-specific half of ci.yml's backend-linux job ==="
	NOCX_LOCAL_SSH_PKGS='$(LOCAL_SSH_OS_PKGS)' \
	NOCX_CI_TEST_P='$(GO_TEST_P)' \
	  ./scripts/ci-linux.sh -- $(OS_PKGS)

# ci-os-split re-derives the OS package list from the build constraints and
# fails when OS_PKG_DIRS has drifted from it. Without this the list is a
# hand-kept copy of a fact the compiler already knows, and the first package
# to grow a _darwin.go would quietly stop being covered by ci-mac.
#
# A GOOS, not merely a build line. The first version asked only whether a
# package had a `//go:build` at all, which cannot tell `//go:build linux` from
# `//go:build release` — and the repo already contained both. It went unseen
# because the check ran in no composite: wiring it into ci-full flagged
# internal/log (release/!release, added by bea5b6f) on the first run, while
# internal/storage — the SAME constraint shape — sat inside OS_PKG_DIRS
# unflagged. Two packages, one rule, opposite verdicts (nocx-aruz).
GOOS_RE := (aix|android|darwin|dragonfly|freebsd|hurd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows|unix)

# In the OS set although no build line names a GOOS. The derivation cannot
# supply a reason, so each one is stated here:
#
#   cmd/check-helper-signature verifies Mach-O fixtures with Apple's codesign
#                              in its Darwin-only regression test.
#   internal/pty      portable source (creack/pty) whose BEHAVIOUR is the
#                     platform's — it hangs on a macOS workstation while green
#                     on the runner (nocx-58gq).
#   internal/storage  the shipped profile directory is behind `-tags release`
#                     (appdir.go). Not a GOOS, but it is the one package whose
#                     tested code differs between what a developer builds and
#                     what ships, and ci-mac is what runs the release-tag pass.
# internal/shellintegration is NOT here, and the reason is worth stating
# because it is the package you would expect to be. Its behaviour is the
# platform's shell — macOS ships GNU bash 3.2.57, where a bash-4 construct is a
# syntax error at PARSE time (nocx-cn86) — but that dimension is a BASH
# VERSION, not an operating system, and scripts/install-bash32.sh puts a real
# 3.2 on the Linux runner. requireBash32 resolves it there and /bin/bash on a
# Mac, so TestBashScript_ParsesUnderBash32 and the channel-exec bash32 leg
# measure the same shell on either side. Keeping the package on macos-latest
# would buy the OS around the shell, not the shell.
OS_EXEMPT := cmd/check-helper-signature internal/pty internal/storage

# The workflow asks for the split rather than carrying a copy of it. ci.yml's
# ci-backend and ci-linux jobs need the same two package sets these targets
# use, and a list written twice is two lists: the day one grows a package the
# other does not, a package silently runs nowhere or twice and both files
# still read as correct. One owner, asked over `make -s` (AD-8).
print-os-pkgs:
	@echo '$(OS_PKGS)'

# THE PORTABLE HALF OF ./..., DERIVED ONCE (nocx-eo47x). It is held as a
# COMMAND rather than an expanded list so that both callers can share the one
# derivation: CI asks over `make -s print-portable-pkgs`, and `ci-backend`
# hands the same thing to the runner.
#
# IT IS COMMAND TEXT AND NOT `$$($(MAKE) -s ...)` ON PURPOSE, and that is the
# defect this replaced. make treats a recipe line that mentions $(MAKE) as
# RECURSIVE and runs it even under -n, so `make -n ci-backend` — a dry run —
# really built the ubuntu-24.04 image, took the shared container gate lock and
# ran a containerized leg, with the package list set to the PRINTED TEXT of the
# derivation instead of its output (it died on `package go is not in std`).
# Held as text, this expands into something make only PRINTS under -n.
PORTABLE_PKGS_CMD = $(GO) list ./... | grep -vE 'nocx/$(OS_PKG_RE)(/|$$)' | grep -vE 'nocx/$(PORTABLE_EXEMPT_RE)(/|$$)'

print-portable-pkgs:
	@$(PORTABLE_PKGS_CMD)

# The tagged set (nocx-xk1di), by the same rule: ci.yml's jobs ask for the half
# they own rather than carrying a copy. print-local-ssh-pkgs is the whole set,
# for the places with no half to attribute — ci-mac's lint pass and a host's
# test-ci run it at once.
print-local-ssh-pkgs:
	@echo '$(LOCAL_SSH_PKGS)'

print-os-local-ssh-pkgs:
	@echo '$(LOCAL_SSH_OS_PKGS)'

print-portable-local-ssh-pkgs:
	@echo '$(LOCAL_SSH_PORTABLE_PKGS)'

# testdata holds fixtures that tests may explicitly spawn, not build packages:
# go list ./... excludes it. Derive the OS split from the same build universe,
# rather than requiring fixture packages in OS_PKG_DIRS.
ci-os-split:
	@echo "=== the OS split is derived from the build constraints, not remembered ==="
	@derived=$$(grep -rlE '^//go:build.*$(GOOS_RE)' --include='*.go' \
	  --exclude-dir=node_modules --exclude-dir=worktrees --exclude-dir=testdata . \
	  | grep -v '_test\.go$$' | xargs -n1 dirname | sed 's|^\./||' | sort -u \
	  | while read -r d; do \
	      p=$$d; nested=""; \
	      while [ "$$p" != "." ] && [ -n "$$p" ]; do \
	        if [ -f "$$p/go.mod" ]; then nested=1; break; fi; p=$$(dirname "$$p"); \
	      done; \
	      [ -z "$$nested" ] && echo "$$d"; \
	    done \
	  | tr '\n' ' '); \
	missing=""; \
	for d in $$derived; do \
	  case " $(OS_PKG_DIRS) " in *" $$d "*) ;; *) missing="$$missing $$d";; esac; \
	done; \
	extra=""; \
	for d in $(OS_PKG_DIRS); do \
	  case " $$derived " in *" $$d "*) ;; *) \
	    case " $(OS_EXEMPT) " in *" $$d "*) ;; *) extra="$$extra $$d";; esac ;; \
	  esac; \
	done; \
	rc=0; \
	if [ -n "$$missing" ]; then \
	  echo "FAIL: names a GOOS but is not in OS_PKG_DIRS:$$missing"; rc=1; fi; \
	if [ -n "$$extra" ]; then \
	  echo "FAIL: in OS_PKG_DIRS, names no GOOS, and is not in OS_EXEMPT:$$extra"; rc=1; fi; \
	$(MAC_TESTS) check $(OS_PKG_DIRS) || rc=1; \
	if [ $$rc = 0 ]; then echo "ok"; fi; \
	exit $$rc

# ci-local-ssh-split is the same check for the OTHER build constraint this file
# is partitioned by (nocx-xk1di), and it exists for the same reason:
# LOCAL_SSH_PKG_DIRS is a hand-kept copy of a fact the compiler already knows,
# and a package that grows its first tagged file must not be able to leave its
# tagged tests running in no CI job — which is exactly the defect being fixed
# here, reached by omission rather than by a wrong list.
#
# Two differences from ci-os-split, both deliberate. It does NOT skip _test.go
# files: internal/app and internal/helper/tunnelchan are packages whose only
# tagged file is a test, and they are the whole reason the list exists. And it
# also asserts the partition is not degenerate — a set that landed entirely in
# one half would leave one job running an empty package list, which reads as a
# pass while measuring nothing.
ci-local-ssh-split:
	@echo "=== the packages carrying $(LOCAL_SSH_TAG) are derived from the build constraints, not remembered ==="
	@derived=$$(grep -rlE '$(LOCAL_SSH_RE)' --include='*.go' \
	  --exclude-dir=node_modules --exclude-dir=worktrees . \
	  | xargs -n1 dirname | sed 's|^\./||' | sort -u | tr '\n' ' '); \
	listed="$(strip $(LOCAL_SSH_PKG_DIRS))"; \
	missing=""; \
	for d in $$derived; do \
	  case " $$listed " in *" $$d "*) ;; *) missing="$$missing $$d";; esac; \
	done; \
	extra=""; \
	for d in $$listed; do \
	  case " $$derived " in *" $$d "*) ;; *) extra="$$extra $$d";; esac; \
	done; \
	rc=0; \
	if [ -n "$$missing" ]; then \
	  echo "FAIL: carries $(LOCAL_SSH_TAG) but is not in LOCAL_SSH_PKG_DIRS:$$missing"; \
	  echo "      its tagged tests would run in no CI job"; rc=1; fi; \
	if [ -n "$$extra" ]; then \
	  echo "FAIL: in LOCAL_SSH_PKG_DIRS and carries no $(LOCAL_SSH_TAG) file:$$extra"; rc=1; fi; \
	if [ -z "$(strip $(LOCAL_SSH_OS_PKGS))" ] || [ -z "$(strip $(LOCAL_SSH_PORTABLE_PKGS))" ]; then \
	  echo "FAIL: the tagged set is entirely in one half, so one job would run an empty package list"; rc=1; fi; \
	if [ $$rc = 0 ]; then echo "ok"; fi; \
	exit $$rc

# ci-mac is the ONLY gate with no container, because macos-latest is the
# target OS and Docker on a Mac runs Linux. It is therefore also the only one
# that runs against a real machine with a real login keychain, so it is NOT in
# `make ci` — you run it by hand, when a Darwin-specific failure needs
# reproducing.
#
# Hermetic by construction, and it refuses to start otherwise. The three
# variables below move the profile directory, the home directory and the
# temporary root off the developer's own; without them this suite spawns real
# shells that read the developer's rc files and writes where the developer
# lives. That is not hypothetical — an e2e run once reset this developer's
# settings and theme on every pass (nocx-ti8w), and a shell test never reached
# prompt_ready here while passing on an empty runner because ~/.bashrc loads a
# second prompt integration (nocx-58gq).
#
# The keychain is the one thing a directory cannot move: go-keyring talks to
# the Keychain service, and app.New probes the system vault provider on every
# backend start. That probe is a real keychain write and it is stated here
# rather than pretended away.
# The teardown is the dangerous half of this target, so it is written to be
# incapable of the accident rather than merely unlikely to have it.
#
# It used to be `trap 'rm -rf "$$root"' EXIT`, with $$root expanded when the
# trap FIRES. Everything then rests on that one variable still holding what
# mktemp returned: an `rm -rf` under a HOME this recipe itself redirects is one
# unset variable away from `rm -rf ""` — and one mistaken assignment away from
# something much worse. Nothing checked it, and the target's whole job is to
# delete a directory tree.
#
# So the path is checked against the temporary root it must live under, at
# creation AND again inside the trap, and rm runs only if the pattern holds.
# An unset, empty, relative or reassigned $$root fails the case and the trap
# says so instead of deleting. `rm -rf --` on top, so a path that somehow began
# with a dash could not be read as options.
#
# The chmod is not tidiness: Go makes every file in the module cache
# read-only, and the disposable HOME grew one (GOPATH defaults to $$HOME/go),
# so the old teardown died with a screenful of "Permission denied" and left
# the tree behind on every run. GOMODCACHE and GOCACHE now point at the host's
# real caches — they are build artefacts, not the user's documents, and they
# are not what a disposable root exists to protect — so nothing read-only
# lands inside it at all. The chmod stays as the belt to that braces.
ci-mac:
	@echo "=== ci-mac: the tests macOS alone can run, natively, in a disposable root ==="
	@$(MAC_SELECTION_CMD)
	@$(MAC_CHECK_CMD)
	@set -eu; \
	  tmpbase="$${TMPDIR:-/tmp}"; tmpbase="$${tmpbase%/}"; \
	  case "$$tmpbase" in \
	    /*) ;; \
	    *) echo "ci-mac: TMPDIR '$$tmpbase' is not absolute — refusing to run" >&2; exit 1 ;; \
	  esac; \
	  root="$$(mktemp -d "$$tmpbase/nocx-ci-mac.XXXXXX")"; \
	  case "$$root" in \
	    "$$tmpbase"/nocx-ci-mac.??????*) ;; \
	    *) echo "ci-mac: mktemp produced '$$root', which is not under '$$tmpbase' — refusing to run" >&2; exit 1 ;; \
	  esac; \
	  echo "disposable root: $$root"; \
	  gomodcache="$$($(GO) env GOMODCACHE)"; gocache="$$($(GO) env GOCACHE)"; \
	  cleanup() { \
	    case "$${root:-}" in \
	      "$$tmpbase"/nocx-ci-mac.??????*) \
	        chmod -R u+w "$$root" 2>/dev/null || true; \
	        rm -rf -- "$$root" ;; \
	      *) echo "ci-mac: refusing to remove '$${root:-<unset>}' — not under '$$tmpbase'" >&2 ;; \
	    esac; \
	  }; \
	  trap cleanup EXIT INT TERM; \
	  MAC_TEST_SELECT="$$($(MAC_TESTS) select $(OS_PKG_DIRS))" \
	  MAC_TEST_PKGS="$$($(MAC_TESTS) pkgs $(OS_PKG_DIRS))" \
	  NOCX_TEST_APP_DIR="$$root/profile" HOME="$$root/home" TMPDIR="$$root/tmp" \
	  GOMODCACHE="$$gomodcache" GOCACHE="$$gocache" \
	  sh -c 'mkdir -p "$$NOCX_TEST_APP_DIR" "$$HOME" "$$TMPDIR" && \
	         $(GO) test -race -count=1 -p $(GO_TEST_P) -tags gtk3,nocx_framecheck \
	           -run "$$MAC_TEST_SELECT" $$MAC_TEST_PKGS'
	@echo ""
	@echo "=== ci-mac green — NOTE: the login keychain is shared with your Mac"
	@echo "    and is the one thing a disposable root cannot isolate. ==="

ci-frontend:
	@echo "=== ci-frontend: ci.yml's frontend job, on the runner's node 24 ==="
	./scripts/ci-frontend.sh

ci-e2e:
	@echo "=== ci-e2e: ci.yml's e2e jobs, the same image and command ==="
	@echo "    (CI runs one job per browser in parallel; this runs both in sequence)"
	./e2e/run-in-container.sh

lint-ci:
	@echo "=== gofumpt check ==="
	@# Tracked files, not the filesystem walk. `gofumpt -l .` descends into
	@# anything sitting in the working directory, and an agent worktree under
	@# .claude/worktrees/ is a whole second checkout: the gate then reports
	@# another branch's formatting and cannot be made green from here, while CI
	@# — which only ever has tracked files — stays green. git ls-files is what
	@# CI actually sees, and it keeps platform-tagged files a `go list` on this
	@# host would drop (nocx-04noc).
	$(GOFUMPT) -l $$(git ls-files '*.go')
	@test -z "$$($(GOFUMPT) -l $$(git ls-files '*.go'))" || (echo "FAIL: files need formatting" && exit 1)
	@echo ""
	@echo "=== golangci-lint ==="
	@# The platform tags every other Go target here carries. Without them
	@# golangci-lint cannot load wails' internal webview package on a Linux
	@# host and dies before it lints anything, which took `make ci-full` --
	@# the gate AGENTS.md names -- out entirely for anyone not on macOS.
	@# Empty on macOS, so that runner keeps running exactly `run ./...`.
	@# GOGC/GOMEMLIMIT are the memory bound (nocx-n7yrq) — the same `run ./...`,
	@# the same linters, a heap that does not grow to 3.4 GB on a shared box.
	GOGC=$(GOLANGCI_GOGC) GOMEMLIMIT=$(GOLANGCI_GOMEMLIMIT) \
	  $(GOLANGCI_LINT) run $(GOLANGCI_BUILD_TAGS) ./...
	@echo ""
	@echo "=== golangci-lint (the packages that exist only under $(LOCAL_SSH_TAG)) ==="
	@# A SECOND pass, because the tag and the absence of the tag select different
	@# files. The pass above lints the untagged half — and is the only one that
	@# ever sees cmd/nocx-helper's `!nocx_local_ssh` pair — while this one lints
	@# the tagged files, which no lint pass in this repository had ever seen
	@# (nocx-xk1di). Scoped to the packages that carry one, because the tag can
	@# change no other package, and golangci-lint over ./... twice is minutes
	@# spent to lint the same files again.
	GOGC=$(GOLANGCI_GOGC) GOMEMLIMIT=$(GOLANGCI_GOMEMLIMIT) \
	  $(GOLANGCI_LINT) run $(GOLANGCI_LOCAL_SSH_TAGS) $(LOCAL_SSH_PKGS)

# THE ONE PACKAGE A HOST IS NOT REQUIRED TO BE ABLE TO RUN, and why this
# target is no longer a bare `go test ./...`.
#
# internal/shellintegration drives the shipped script through the OLDEST bash
# the product must work on — macOS's frozen /bin/bash 3.2.57 — and it FAILS
# rather than skips when there is none (requireBash32, nocx-cn86). That is
# deliberate and it is not up for renegotiation: a skip there is exactly how a
# real 3.2 regression reports green on every Linux machine in the project,
# which is the shape of defect that shipped once already.
#
# macOS has that bash. A Linux host has one only after scripts/install-bash32.sh
# has been run, and the container images bake it in for precisely this reason.
# So on a Linux host without the fixture this package CANNOT run here — and
# before this it took `make ci-full` with it, on twelve tests, permanently.
# A mandatory gate that can never come back green is a gate nobody runs, which
# costs more than the checks it was protecting (nocx-9jomd).
#
# So the host leg says which package it is not the place for, and where that
# package IS run, instead of failing on a fixture it was never going to have:
#
#   ci-backend runs internal/shellintegration in ubuntu-24.04 with the fixture
#   installed, twice, once per keyring variant. ci-backend and ci-linux
#   partition ./... EXACTLY — ci-os-split is the check that keeps the partition
#   honest — so a package deferred here is by construction run there. Nothing
#   is dropped from `make ci-full`; one package moves from its host leg to its
#   containerized leg, which is where the other sixteen platform-specific
#   packages already are.
#
# THE CONDITION IS EVIDENCE, NOT A FLAG. scripts/have-bash32.sh asks this
# machine for a bash that answers `--version` as 3.2 — the same question, over
# the same three candidate names, that requireBash32 asks, kept in step by
# TestBash32Probe_AgreesWithTheSuite. A variable someone exports would answer
# "was this checked" with "somebody said so", which is a skip with extra steps.
# Install the fixture and the package comes back here with no flag to unset.
#
# WHAT WAS REJECTED. Teaching requireBash32 to pass when "a containerized run
# covers this" cannot be done from evidence: nothing inside the test process
# can know whether ci-backend ever ran, so it would have to be told — a skip
# wearing a state file. And narrowing by test name rather than by package would
# put the gate in the business of listing which tests touch bash 3.2, a list
# that goes stale silently the first time one is added.
BASH32_PKG := internal/shellintegration

test-ci:
	@echo "=== go test -race ==="
	@set -eu; \
	  notice=""; \
	  if bash32=$$(./scripts/have-bash32.sh); then \
	    echo "GNU bash 3.2 is present ($$bash32): the whole tree runs on this host"; \
	    pkgs="$$($(GO) list ./...)"; \
	  else \
	    pkgs="$$($(GO) list ./... | grep -vE 'nocx/$(BASH32_PKG)(/|$$)')"; \
	    notice="NOT RUN HERE: ./$(BASH32_PKG)/... — this host has no GNU bash 3.2\n\
  Its suite fails rather than skips without one, deliberately (nocx-cn86).\n\
  It is run by 'make ci-backend' (ubuntu-24.04, fixture installed, both keyring\n\
  variants), which 'make ci-full' runs — so ci-full still covers it and this leg\n\
  does not. To run it here: sudo scripts/install-bash32.sh"; \
	    printf '%b\n' "$$notice"; \
	  fi; \
	  run_claude=0; \
	  if claude=$$(./scripts/have-claude.sh); then \
	    echo "Claude Code is installed and authenticated ($$claude): vendor conformance runs on this host, in a pass of its own"; \
	    claude_notice=""; \
	    run_claude=1; \
	  else \
	    claude_rc=$$?; \
	    if [ "$$claude_rc" -eq 1 ]; then \
	      claude_notice="NOT RUN HERE: ./$(CLAUDE_CONFORMANCE_PKG)/... — Claude Code is not installed.\n\
  Install Claude Code before running the vendor conformance check."; \
	    else \
	      claude_notice="NOT RUN HERE: ./$(CLAUDE_CONFORMANCE_PKG)/... — Claude Code is installed but not authenticated.\n\
  Run 'claude auth login' before running the vendor conformance check."; \
	    fi; \
	    printf '%b\n' "$$claude_notice"; \
	  fi; \
	  pkgs="$$(printf '%s\n' "$$pkgs" | grep -vE 'nocx/$(CLAUDE_CONFORMANCE_PKG)(/|$$)')"; \
	  $(GO) test -race -count=1 -p $(GO_TEST_P) -tags "$(FRAMECHECK_TEST_TAGS)" $$pkgs; \
	  if [ "$$run_claude" -eq 1 ]; then \
	    echo ""; \
	    echo "--- ./$(CLAUDE_CONFORMANCE_PKG)/... alone: it drives a live vendor CLI ---"; \
	    $(GO) test -race -count=1 $(if $(WAILS_PLATFORM_TAGS),-tags "$(WAILS_PLATFORM_TAGS)") ./$(CLAUDE_CONFORMANCE_PKG)/...; \
	    echo ""; \
	    echo "--- TestARealClaudeCoordinatorAnswersTheFolderTrustDialog alone (nocx-f545a.5): a real Claude Code worker meets and answers its own folder-trust dialog ---"; \
	    NOCX_REAL_CLAUDE_WORKER=1 $(GO) test -race -count=1 $(if $(WAILS_PLATFORM_TAGS),-tags "$(WAILS_PLATFORM_TAGS)") -run '^TestARealClaudeCoordinatorAnswersTheFolderTrustDialog$$' ./internal/app; \
	  fi; \
	  if [ -n "$$notice" ]; then echo ""; printf '%b\n' "$$notice"; fi; \
	  if [ -n "$$claude_notice" ]; then echo ""; printf '%b\n' "$$claude_notice"; fi
	@echo ""
	@echo "=== go test -race -tags release (the shipped profile directory) ==="
	@# The shipped profile directory lives behind `-tags release`
	@# (internal/storage/appdir.go), so the ordinary run never compiles it. The
	@# `backend` job runs this; this target did not, which is exactly the kind
	@# of gap that makes a green local gate mean nothing.
	$(GO) test -race -count=1 -p $(GO_TEST_P) -tags release ./internal/storage/...
	@echo ""
	@# The allocation budgets skip themselves under -race; this is where the
	@# host gate measures them (see test-alloc-budgets).
	@$(MAKE) -s test-alloc-budgets
	@echo ""
	@echo "=== go test -race -tags $(LOCAL_SSH_TAGS),nocx_framecheck (this machine's helper, the one with the ssh client) ==="
	@# The other build constraint the suite is partitioned by, and the second
	@# pass it needs (nocx-xk1di): the run above is the UNTAGGED build — the
	@# artifact `make helpers` ships — and these are the packages whose files
	@# exist only under $(LOCAL_SSH_TAG). A package all of whose Go files carry
	@# the tag does not appear in `go list ./...`, so no pass here ever compiled
	@# it, let alone ran its tests. LOCAL_SSH_PKGS is derived and checked by
	@# `make ci-local-ssh-split` — one list, asked for by ci.yml's jobs too.
	$(GO) test -race -count=1 -p $(GO_TEST_P) -tags "$(LOCAL_SSH_TAGS),nocx_framecheck" $(LOCAL_SSH_PKGS)

build-ci:
	@echo "=== go build ./... ==="
	$(WAILS_GO) build $(if $(WAILS_PLATFORM_TAGS),-tags "$(WAILS_PLATFORM_TAGS)") ./...

# The repo-root gates: a different eslint config and a different tree from
# frontend/'s, covering e2e/, the hooks and the config files. They ran ONLY in
# the pre-commit hook, where they had been dying on EACCES against the e2e
# container's root-owned output — and a crashing gate reports nothing, so 19
# lint errors and 15 unformatted files accumulated behind it before CI grew
# steps for them (nocx-z9s9.8). Nothing local ran them until now.
root-ci:
	@echo "=== repo root (e2e, hooks, config) ==="
	@if [ ! -d node_modules ]; then echo "FAIL: node_modules not found — run 'npm ci' first"; exit 1; fi
	@echo "--- tsc --noEmit (the e2e suite) ---"
	npm run typecheck
	@echo "--- eslint ---"
	npm run lint
	@echo "--- prettier check ---"
	npm run format:check
	@echo "--- every spec file is collected ---"
	node e2e/check-coverage.mjs
	@echo "--- the hook's frontend lock (two hooks, two processes) ---"
	node --test .githooks/pre-commit.test.mjs

frontend-ci:
	@echo "=== frontend ==="
	@if [ ! -d frontend/node_modules ]; then echo "FAIL: frontend/node_modules not found — run 'cd frontend && npm ci' first"; exit 1; fi
	@echo "--- prettier check ---"
	cd frontend && npm run format:check
	@echo "--- eslint ---"
	cd frontend && npm run lint
	@echo "--- tsc --noEmit ---"
	cd frontend && npm run typecheck
	@echo "--- vitest ---"
	cd frontend && npm test
	@echo "--- vite build ---"
	cd frontend && npm run build
