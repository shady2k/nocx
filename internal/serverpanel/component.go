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
	"strings"

	"github.com/shady2k/nocx/internal/update"
)

// ComponentProtocol is the bridge identity this build serves — the same one in
// bridge.go, `davish-panel-v4` (ADR-668rgf1b): one strict protocol with typed
// forms per operation, which the bridge authenticates its child with on
// `hello`. A downloaded component declares the protocol it speaks in its signed
// manifest, and a mismatch is refused before a child starts rather than
// discovered as a timeout in the panel.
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
	// ResolveCurrent returns the verified binary, or update.ErrNoComponent when
	// nothing is installed.
	ResolveCurrent() (string, error)
}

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
	path, err := l.Cache.ResolveCurrent()
	switch {
	case err == nil:
		return path, "", true
	case errors.Is(err, update.ErrNoComponent):
		return "", "", false
	default:
		return "", ReasonComponentRefused, true
	}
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
