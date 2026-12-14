package serverpanel

// Where the panel's executable comes from, and why there is none.
//
// # One question, one owner
//
// "Which davish do I launch" is answered here and nowhere else. It used to be
// answered inside the composition root by a function that looked at one
// environment variable and PATH; the moment a verified copy also exists, that
// function and this one would be two answers that agree until they don't — the
// defect AD-8 names.
//
// # The order, and why each step is where it is
//
//   - `NOCX_DAVISH_BIN` wins and is NOT verified. It is how a developer points a
//     dev stand at a checkout of the fork; verifying it would demand a signed
//     manifest for a build that has never been released, which is the opposite
//     of what a developer needs. The environment variable is the developer's
//     own machine, not a delivery channel.
//   - the verified cache is next: the copy nocx downloaded, checked and
//     activated. It is re-verified on every launch (ComponentCache.Resolve),
//     because the bytes on disk are data and data changes between two starts.
//   - PATH is last, because a person who installed the fork themselves has a
//     working panel and no reason to be told to download anything. This is not
//     a second delivery channel: nothing here is verified, and the panel says
//     nothing about provenance for a copy somebody else put on their machine.
//   - nothing left is an ordinary state, not an error: the panel offers the
//     download.
//
// # The reasons
//
// The launcher's answer is a URL or a reason, and the reason is what a person
// reads instead of an empty frame. "No component" and "the component failed its
// checks" are different sentences, because the first is answered by a download
// and the second by a download that replaces a copy that is already there.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/shady2k/nocx/internal/update"
)

// ComponentProtocol is the bridge identity this build authenticates on
// `hello`. The shared host transport adds privileged exec in v7. A downloaded
// component declares the protocol it speaks in its signed manifest, so a
// mismatch is refused before a child starts.
//
// It is DERIVED from bridgeVersion rather than repeated, because the two
// spellings are one protocol: they disagreed silently once (the bridge spoke v3
// while this line still said v2), and then no component could be installed and
// no installed component could start. Moving the frames moves this with them,
// and TestComponentProtocolIsTheBridgeProtocol holds the two together.
const ComponentProtocol = bridgeVersion

// Executable answers the path to launch for one frame, or the reason there is
// none. It is called on EVERY bootstrap: a component can be installed while the
// application is running, and a launcher that captured a path at startup would
// keep saying "not installed" until a restart.
type Executable func() (path string, reason string)

// ComponentSource is the one thing the locator needs from the cache: the
// verified executable, or the named refusal. It is an interface so a test can
// answer without a signed manifest on disk, and so this package does not depend
// on how the cache stores bytes.
type ComponentSource interface {
	// ResolveCurrent returns the verified binary AND the version of that same
	// copy, or update.ErrNoComponent when nothing is installed. One call,
	// because the floor is compared with the copy that will run: a version
	// asked in a second call can belong to another copy while an install
	// switches `current` (nocx-e6kmg.44, ALX-3470).
	ResolveCurrent() (path, version string, err error)
}

// MinimumComponent is the OLDEST component version this build can use.
//
// WHY A VERSION AND NOT THE PROTOCOL. The bridge protocol names a WIRE SHAPE,
// and a component bugfix keeps the wire it speaks: `1.16.0-panel.2` fixed the
// panel refusing its own subresources and still spoke `davish-panel-v3`. A cache
// that compared the protocol alone therefore kept launching a copy whose
// behaviour this build had already replaced, which is exactly how a published
// fix never reached the machine that reported the bug (ALX-3419, ALX-3470).
// This constant is the build saying what it needs; a component release that a
// shipped build must never run again raises it in the same commit that raises
// its floor.
//
// An empty value disables the check, which is what a build with no delivery
// channel wants: it cannot replace what it would refuse.
//
// ADR-st1sy0yd is why this is a version and not the protocol, and what a release
// owes when it raises it.
//
// RAISED FOR THE V4 PAIR: `1.16.0-panel.2` speaks `davish-panel-v3` over the one
// operation it knew, and the signed v4 pair used the
// shared transport. Leaving the floor at the v3 copy would let a cache keep
// launching it and refuse it at the handshake instead of replacing it, so the
// pair moves together (ADR-95c7kv0s, ALX-3502).
//
// RAISED AGAIN FOR THE DESIGN P0s: `1.16.1-panel.2` drew the launcher's traffic
// lights inside the frame and showed raw transport text where the catalogue has
// a sentence (ALX-3507). The wire did not change, so the protocol cannot carry
// this, and a floor left at panel.2 keeps launching the copy those findings are
// about. `1.16.1-panel.3` is the release that replaces it.
//
// RAISED ONCE MORE FOR THE HEADLESS BUILD: `1.16.1-panel.3`'s macOS artifact was
// the desktop application, not the panel (`make panel-macos` with `-tags panel`
// is what produces the component). `1.16.1-panel.5` is the panel build on both
// platforms — no desktop frontend in the frame, and a static Linux executable
// that starts without system WebKitGTK. Nothing on the wire changed, so the
// protocol cannot say this either; the floor is what makes an installed panel.3
// be replaced rather than kept (`nocx-e6kmg.5`).
//
// RAISED FOR THE CLEAN LINE: `1.16.1-panel.5` was built from the fork tree the
// owner retired on 12.12 (ALX-3831 §2.4), so it carries a base nobody maintains.
// `1.16.2-panel.6` is the panel on Davish v1.16.2 with the same host transport
// and the same wire, and the floor is what makes an installed panel.5 be
// replaced by it (`nocx-e6kmg.10`).
//
// `1.16.2-panel.7` includes the embedded Logs palette and Files transfer fixes.
// The floor makes an installed panel.6 eligible for replacement through the
// signed component channel.
//
// The v6 pair adds Files search and versioned removal. The v5 component
// predates the bindings and must be replaced together with the launcher.
//
// The v8 pair supports protected shell lines. The signed v7 component cannot
// serve this bridge and is replaced by panel.10 (ALX-4058).
const MinimumComponent = "1.16.2-panel.10"

// Locator is the production resolver. Its zero value is not usable: LookPath
// and Cache may be nil, but Env "" with both nil answers "not installed".
type Locator struct {
	// Env is the value of NOCX_DAVISH_BIN, empty when unset. A relative value
	// is searched through LookPath like the bare name it is; an absolute one
	// must name an existing file.
	Env string
	// Cache is the verified component cache (update.ComponentCache in
	// production). Nil means this build has no delivery channel configured, and
	// the panel offers nothing to download.
	Cache ComponentSource
	// LookPath is exec.LookPath in production; nil disables the PATH step.
	LookPath func(string) (string, error)
}

// Executable implements Executable over the order documented above.
func (l Locator) Executable() (string, string) {
	if path := l.devBinary(); path != "" {
		return path, ""
	}
	path, reason, found := l.cachedBinary()
	if found {
		return path, reason
	}
	if path := l.pathBinary(); path != "" {
		return path, ""
	}
	return "", ReasonDavishNotInstalled
}

// devBinary resolves the explicit override: an existing absolute path is
// used as given, and a bare name is searched.
func (l Locator) devBinary() string {
	if l.Env == "" {
		return ""
	}
	if filepath.IsAbs(l.Env) {
		info, err := os.Stat(l.Env)
		if err != nil || info.IsDir() {
			return ""
		}
		return l.Env
	}
	path, err := l.lookPath(l.Env)
	if err != nil {
		return ""
	}
	return path
}

// cachedBinary answers from the cache when there is something to answer with.
// `found` is false only when the cache holds nothing at all — a refusal is an
// answer, because a person who installed the component and got a broken copy
// needs "download it again", not "not installed".
func (l Locator) cachedBinary() (path, reason string, found bool) {
	if l.Cache == nil {
		return "", "", false
	}
	path, version, err := l.Cache.ResolveCurrent()
	switch {
	case err == nil:
		// THE COPY PASSED ITS CHECKS AND MAY STILL BE TOO OLD. It was activated
		// by an older build, and its bytes are exactly the bytes that build
		// wanted — a signed, verified copy of behaviour this one replaced. The
		// version compared here is the one that arrived with this path, so the
		// floor and the launch name one copy. A version the resolved copy cannot
		// name is treated the same way: the answer is the signed download that
		// replaces it, never a child launched on a guess.
		if componentTooOld(version, MinimumComponent) {
			return "", ReasonComponentOutdated, true
		}
		return path, "", true
	case errors.Is(err, update.ErrNoComponent):
		return "", "", false
	default:
		return "", ReasonComponentRefused, true
	}
}

// componentTooOld reports whether the resolved copy is older than the build's
// floor. version is the one carried by the same resolution as the path, so the
// comparison can never be about another copy (nocx-e6kmg.44).
//
// An empty floor disables the check: a build with no delivery channel cannot
// replace what it would refuse. A resolved copy that cannot name its version is
// NOT evidence that the copy is fine: the floor is the build's, and a build that
// cannot compare cannot promise the behaviour it asks for — it answers outdated,
// and the download replaces it. What is fail-closed is the absence of a version
// at the RESOLVED copy, never another copy's version.
func componentTooOld(version, floor string) bool {
	if floor == "" {
		return false
	}
	if version == "" {
		return true
	}
	return !componentAtLeast(version, floor)
}

// componentAtLeast reports whether have is want or newer, comparing the version
// spellings a component manifest may carry: runs of digits compare as numbers,
// the rest as text, and a version that runs out first is the older one. It is
// deliberately small — segment-wise comparison, no ranges, no operators — because
// the only question asked of it is "is this copy older than what I need".
func componentAtLeast(have, want string) bool {
	h, w := versionSegments(have), versionSegments(want)
	for i := 0; i < len(h) && i < len(w); i++ {
		a, b := h[i], w[i]
		if a == b {
			continue
		}
		if an, aerr := strconv.Atoi(a); aerr == nil {
			if bn, berr := strconv.Atoi(b); berr == nil {
				return an > bn
			}
			// A number and a word at the same place: the number names a versioned
			// part (1.16.0-panel.2), the word a pre-release label (1.16.0-rc).
			// The number is the newer spelling.
			return true
		}
		if _, berr := strconv.Atoi(b); berr == nil {
			return false
		}
		return a > b
	}
	return len(h) >= len(w)
}

// versionSegments splits a version on anything that is not a letter or a digit:
// `1.16.0-panel.2` is 1,16,0,panel,2 — the units a component release bumps.
func versionSegments(v string) []string {
	return strings.FieldsFunc(strings.TrimSpace(v), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func (l Locator) pathBinary() string {
	path, err := l.lookPath("davish")
	if err != nil {
		return ""
	}
	return path
}

func (l Locator) lookPath(name string) (string, error) {
	if l.LookPath == nil {
		return "", exec.ErrNotFound
	}
	return l.LookPath(name)
}

// CleanEnvValue trims the whitespace a shell can leave on an exported value.
// One reader, so a stray newline is not a different answer in one place.
func CleanEnvValue(v string) string { return strings.TrimSpace(v) }
