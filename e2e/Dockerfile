# A container that runs the e2e suite's HEADLESS path.
#
# Why this exists: the default path is `wails dev`, and on macOS every backend
# it starts calls sysProv.Probe (internal/app/app.go) — which the source itself
# describes as "a real keychain write". `wails dev` rebuilds and re-signs the
# binary on every run, so macOS re-asks for keychain access each time, and a
# suite that restarts the backend per spec asks continuously. e2e/home-isolation
# .ts redirects $HOME and names the three things that covers; the login keychain
# is a fourth and it is not one of them.
#
# A Linux container has no macOS keychain to ask, so the boundary is the
# container itself rather than a variable a caller could forget. It also runs
# the path AGENTS.md already documents — cmd/nocx-server plus the discovery-socket
# shim: the real Go backend and a real PTY, with no wails, no GTK and no
# display.
#
# What it does NOT replace: WKWebView. The webkit project here is Linux WebKit,
# which is what CI's e2e job drives too, but the shipped app is macOS WKWebView.
# Anything about the real webview still has to be seen on a Mac.
#
# Usage: e2e/run-in-container.sh [playwright args...]

# ARCHITECTURE: the host's, deliberately — and this is the opposite call from
# .githooks/images/ci-linux/Dockerfile, which pins --platform=linux/amd64 to BE
# the runner. Stating it because a reader comparing the two files has to be able
# to tell a decision from an omission.
#
# So this image is linux/arm64 on an Apple Silicon developer machine and
# linux/amd64 on ubuntu-latest. The trade is measured rather than assumed: at
# the same tree, the local container reported 13 failures and CI 12, and the
# deterministic core — five specs, both engines — was IDENTICAL (nocx-cbtc).
# What made the two runs disagree was never the architecture; it was core count,
# which is why run-in-container.sh now defaults to the runner's 4.
#
# Pinning amd64 here would run two browser engines under QEMU on every developer
# machine this product is built on. The ci-linux image can afford that — it runs
# Go tests, and being the runner is its entire purpose. A Playwright suite cannot:
# an 11-minute gate that becomes an hours-long one is a gate nobody runs, and a
# gate nobody runs is the divergence this whole directory exists to remove.
#
# Revisit if a failure ever turns out to be arch-specific. Nothing has been.
FROM mcr.microsoft.com/playwright:v1.61.1-noble

# Go, pinned to go.mod. The suite compiles cmd/nocx-server and cmd/e2e-sshd.
ARG GO_VERSION=1.27.4
RUN set -eux; \
    arch="$(dpkg --print-architecture)"; \
    case "$arch" in \
      amd64) goarch=amd64 ;; \
      arm64) goarch=arm64 ;; \
      *) echo "unsupported arch $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${goarch}.tar.gz" -o /tmp/go.tgz; \
    tar -C /usr/local -xzf /tmp/go.tgz; \
    rm /tmp/go.tgz
ENV PATH="/usr/local/go/bin:/root/go/bin:${PATH}"
ENV GOTOOLCHAIN=go1.27.4
ENV GOSUMDB=sum.golang.org
ENV GOFLAGS=-p=1

# The shells the integration tests drive. They FAIL rather than skip when the
# shell they exist to prove is absent (nocx-gd84), so a thin image would report
# a broken product instead of a missing package — the same reason ci.yml
# installs dash on macOS and zsh on ubuntu.
#
# make, because the stand builds the remote helper's artifacts by calling
# `make helpers-this-machine` on its way up (e2e/stand.ts) rather than keeping a
# second copy of that build matrix. Without it the suite dies in globalSetup —
# and since nocx-ygxjv.10 that target also fetches the pinned libghostty-vt
# archives and compiles the helper through Zig's cc, which is why Zig is
# installed below and `xz-utils` is here.
#
# gnome-keyring and dbus, because one spec is ABOUT a machine that has a
# working OS keystore — that a vault set up there is asked for a passphrase
# anyway (ADR-0050 step 1, e2e/vault.spec.ts case 3). Without them the case
# skips itself honestly and the epic's happy path is never watched, which is
# the failure mode the case's own comment warned about: "the most likely to
# rot silently". dbus-x11 is what carries `dbus-run-session`; there is no X
# server in this image and none is wanted.
RUN apt-get update -qq \
    && apt-get install -y -qq --no-install-recommends \
       bash dash make zsh openssh-client gnome-keyring dbus dbus-x11 xz-utils \
    && rm -rf /var/lib/apt/lists/*

# THE PINNED ZIG, because the stand builds the helper artifacts with
# `make helpers-this-machine` on its way up (e2e/stand.ts) and that target
# compiles through Zig's cc: it is what gives the Linux helper a statically
# linked musl libc, and `vtfetch cc` refuses any Zig but the pinned version.
# The target fails without it.
#
# The darwin targets are NOT built here (nocx-trkgm). Those are the ones
# cross-compiled from Linux against the committed .tbd stubs, the stand builds
# this host's platform alone, and their exerciser is the release workflow's own
# helpers job rather than this image.
#
# The VERSION is the one third_party/libghostty-vt/MANIFEST.json pins, and it
# is repeated here rather than read from there because this build's context is
# e2e/ — nothing from the repository root exists at image-build time. Drift is
# caught rather than shipped: `make helpers` runs `vtfetch zig`, which refuses
# any compiler but the pinned version, and the sha256 below is checked here.
# The sha256 values are ziglang.org's own, from its download index.
ARG ZIG_VERSION=0.16.0
RUN set -eux; \
    arch="$(dpkg --print-architecture)"; \
    case "$arch" in \
      amd64) zig_arch=x86_64;  zig_sha=70e49664a74374b48b51e6f3fdfbf437f6395d42509050588bd49abe52ba3d00 ;; \
      arm64) zig_arch=aarch64; zig_sha=ea4b09bfb22ec6f6c6ceac57ab63efb6b46e17ab08d21f69f3a48b38e1534f17 ;; \
      *) echo "unsupported arch $arch" >&2; exit 1 ;; \
    esac; \
    url="https://ziglang.org/download/${ZIG_VERSION}/zig-${zig_arch}-linux-${ZIG_VERSION}.tar.xz"; \
    curl -fsSL "$url" -o /tmp/zig.tar.xz; \
    echo "${zig_sha}  /tmp/zig.tar.xz" | sha256sum -c -; \
    tar -xJf /tmp/zig.tar.xz -C /opt; \
    rm /tmp/zig.tar.xz; \
    ln -sf "/opt/zig-${zig_arch}-linux-${ZIG_VERSION}/zig" /usr/local/bin/zig; \
    zig version

# The connector's real CLI, pinned for reproducible Settings/model checks.
RUN npm install --global @earendil-works/pi-coding-agent@1.5.2

# The omp connector's real stock CLI, pinned to the upstream 19.7.0 release
# asset and checksum verified in the image build.
ARG OMP_VERSION=19.7.0
RUN set -eux; \
    arch="$(dpkg --print-architecture)"; \
    case "$arch" in \
      amd64) omp_asset=omp-linux-x64;  omp_sha=105989583211dddb13a9c56c0e671f380e33f15ab7f7e4a04250e7eaa441a216 ;; \
      arm64) omp_asset=omp-linux-arm64; omp_sha=00f305e4c1f233ff96893ed0c2483a00caa2b73277da087e3d6284c4c9372435 ;; \
      *) echo "unsupported arch $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/can1357/oh-my-pi/releases/download/v${OMP_VERSION}/${omp_asset}" -o /usr/local/bin/omp; \
    echo "${omp_sha}  /usr/local/bin/omp" | sha256sum -c -; \
    chmod 0755 /usr/local/bin/omp; \
    omp --version

WORKDIR /work
