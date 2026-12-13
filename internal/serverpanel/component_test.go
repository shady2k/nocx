package serverpanel_test

import (
	"errors"
	"os"
	"testing"

	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/update"
)

// fakeCache is the component cache as the locator sees it: one resolution, one
// answer — the path AND the version of that same copy, exactly as the real
// cache does. There is deliberately no way to make it name a version that does
// not belong to the path it answers: two answers are the defect the launcher
// must not be able to ask for (nocx-e6kmg.44).
type fakeCache struct {
	path string
	err  error
	// version is the version of the copy at path. The zero value is the version
	// every test that is not about the floor means: this build's own minimum, so
	// the copy is usable rather than too old.
	version string
	// silent answers a resolved copy that cannot name its own version.
	silent bool
	// calls counts the resolutions the locator made; the launcher must make one.
	calls *int
}

func (c fakeCache) ResolveCurrent() (string, string, error) {
	if c.calls != nil {
		*c.calls = *c.calls + 1
	}
	if c.err != nil {
		return "", "", c.err
	}
	if c.silent {
		return c.path, "", nil
	}
	if c.version == "" {
		return c.path, serverpanel.MinimumComponent, nil
	}
	return c.path, c.version, nil
}

// flipSource answers a DIFFERENT copy on every call. That is what an install
// switching `current` looks like from the launcher's side: the first answer
// names the copy installed at that moment, a second one the copy that replaced
// it. A launcher that asks twice therefore takes one copy's path and another
// copy's version — the defect this fix removes (nocx-e6kmg.44).
type flipSource struct {
	answers []copyAnswer
	calls   int
}

// copyAnswer is one resolution's whole answer.
type copyAnswer struct {
	path, version string
}

func (f *flipSource) ResolveCurrent() (string, string, error) {
	if len(f.answers) == 0 {
		return "", "", update.ErrNoComponent
	}
	at := f.calls
	if at >= len(f.answers) {
		at = len(f.answers) - 1
	}
	f.calls = f.calls + 1
	answer := f.answers[at]
	return answer.path, answer.version, nil
}

// fakePath is PATH: exactly one name is on it, so a test can tell which step of
// the order answered.
func fakePath(t *testing.T, name, path string) func(string) (string, error) {
	t.Helper()
	return func(candidate string) (string, error) {
		if candidate == name {
			return path, nil
		}
		return "", errors.New("executable file not found in $PATH")
	}
}

// The order is the contract: an explicit override, then the verified copy, then
// a copy the person installed themselves, then nothing. Each case below differs
// from the next by ONE step being present, so a locator that consulted them in
// another order fails one of them.
func TestLocatorAnswersInOneOrder(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		locator  serverpanel.Locator
		wantPath string
		wantWhy  string
	}{
		{
			name: "the developer override wins over the cache and PATH",
			locator: serverpanel.Locator{
				Env:      binary,
				Cache:    fakeCache{path: "/cache/1.0.0/davish"},
				LookPath: fakePath(t, "davish", "/usr/bin/davish"),
			},
			wantPath: binary,
		},
		{
			name: "a bare override name is searched like any other",
			locator: serverpanel.Locator{
				Env:      "davish-dev",
				Cache:    fakeCache{path: "/cache/1.0.0/davish"},
				LookPath: fakePath(t, "davish-dev", "/opt/bin/davish-dev"),
			},
			wantPath: "/opt/bin/davish-dev",
		},
		{
			name: "the verified cache wins over a copy on PATH",
			locator: serverpanel.Locator{
				Cache:    fakeCache{path: "/cache/1.0.0/davish"},
				LookPath: fakePath(t, "davish", "/usr/bin/davish"),
			},
			wantPath: "/cache/1.0.0/davish",
		},
		{
			name: "an empty cache falls through to the copy on PATH",
			locator: serverpanel.Locator{
				Cache:    fakeCache{err: update.ErrNoComponent},
				LookPath: fakePath(t, "davish", "/usr/bin/davish"),
			},
			wantPath: "/usr/bin/davish",
		},
		{
			name:    "no cache, no PATH",
			locator: serverpanel.Locator{LookPath: func(string) (string, error) { return "", errors.New("not found") }},
			wantWhy: serverpanel.ReasonDavishNotInstalled,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path, why := tc.locator.Executable()
			if path != tc.wantPath || why != tc.wantWhy {
				t.Fatalf("answered (%q, %q), want (%q, %q)", path, why, tc.wantPath, tc.wantWhy)
			}
		})
	}
}

// A copy that is installed and no longer verifies is NOT "not installed", and
// it does not fall through to an unverified copy on PATH: the person has the
// component, they need to know it is broken, and a silent substitution would
// run bytes nobody signed while telling them nothing.
func TestLocatorRefusesRatherThanSubstituting(t *testing.T) {
	t.Parallel()
	locator := serverpanel.Locator{
		Cache:    fakeCache{err: errors.New("component sha256: /cache/1.0.0/davish does not match the signed manifest")},
		LookPath: fakePath(t, "davish", "/usr/bin/davish"),
	}
	path, why := locator.Executable()
	if path != "" {
		t.Fatalf("a refused component answered with %q", path)
	}
	if why != serverpanel.ReasonComponentRefused {
		t.Fatalf("reason %q, want %q", why, serverpanel.ReasonComponentRefused)
	}
}

// A cache that is not configured at all (no delivery channel in this build) is
// not a refusal — it is simply nothing to offer.
func TestLocatorWithoutACacheFallsThroughToPath(t *testing.T) {
	t.Parallel()
	locator := serverpanel.Locator{LookPath: fakePath(t, "davish", "/usr/bin/davish")}
	if path, why := locator.Executable(); path != "/usr/bin/davish" || why != "" {
		t.Fatalf("answered (%q, %q)", path, why)
	}
}

// fixedExecutable is the answer of a caller that already decided: an empty path
// is the reason, not an empty URL.
func TestFixedExecutableAnswersTheReasonForAnEmptyPath(t *testing.T) {
	t.Parallel()
	if path, why := fixedExecutable("/usr/bin/davish")(); path != "/usr/bin/davish" || why != "" {
		t.Fatalf("answered (%q, %q)", path, why)
	}
	if path, why := fixedExecutable("")(); path != "" || why != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("answered (%q, %q)", path, why)
	}
}

// THE FLOOR IS THE VERSION, NOT THE PROTOCOL (ALX-3470). A component bugfix keeps
// the bridge protocol it speaks, so a cache holding yesterday's verified copy
// answered "yes" to every question the launcher used to ask — and the fixed
// component published for the reported bug was never downloaded, never launched,
// and the person kept the broken screen. These two cases are that bug: the
// OLDER copy is refused with the reason that offers the download, and the copy
// at or above the floor still launches.
func TestLocatorRefusesACopyOlderThanThisBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		version string
		silent  bool
		want    string
	}{
		{name: "an older component is outdated", version: "1.16.0-panel.1", want: serverpanel.ReasonComponentOutdated},
		{name: "the previous clean-line component is outdated", version: "1.16.2-panel.6", want: serverpanel.ReasonComponentOutdated},
		{name: "a much newer component launches", version: "1.17.3-panel.1", want: ""},
		{name: "the exact floor launches", version: serverpanel.MinimumComponent, want: ""},
		{name: "a later patch of the same line launches", version: "1.16.2-panel.10", want: ""},
		{name: "a resolved copy that cannot name its version is replaced", silent: true, want: serverpanel.ReasonComponentOutdated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			locator := serverpanel.Locator{
				Cache:    fakeCache{path: "/cache/davish", version: tc.version, silent: tc.silent},
				LookPath: fakePath(t, "davish", "/usr/bin/davish"),
			}
			path, why := locator.Executable()
			if why != tc.want {
				t.Fatalf("reason %q, want %q", why, tc.want)
			}
			// An outdated copy is not substituted with an unverified one on PATH,
			// for the same reason a refused copy is not: the answer is the signed
			// download, not bytes nobody signed.
			if tc.want != "" && path != "" {
				t.Fatalf("an outdated component answered with %q", path)
			}
			if tc.want == "" && path != "/cache/davish" {
				t.Fatalf("a usable component answered with %q", path)
			}
		})
	}
}

// ONE RESOLUTION, ONE COPY (nocx-e6kmg.44). The floor is compared with the
// version that arrived together with the path that will run, and it is asked
// once. The defect these cases exist for was two questions: the launcher took
// the path from one resolution and the version from a second read, so an
// install that switched `current` in between let the floor pass a copy it had
// never judged — and the copy whose bytes ran was the judged one's twin only by
// accident. A floor checked against the wrong binary proves nothing, and the
// window is exactly the update path the floor exists for.
func TestLocatorJudgesTheCopyItLaunches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cache  fakeCache
		path   string
		reason string
	}{
		{
			// The copy it resolved is newer than the floor. A second read would
			// have named an older copy and refused a launch this build can run.
			name:  "a copy above the floor launches as the copy that was resolved",
			cache: fakeCache{path: "/cache/1.17.3-panel.1/davish", version: "1.17.3-panel.1"},
			path:  "/cache/1.17.3-panel.1/davish",
		},
		{
			// The copy it resolved is older than the floor. A second read would
			// have named a newer copy and launched a binary nobody judged.
			name:   "a copy below the floor is refused as the copy that was resolved",
			cache:  fakeCache{path: "/cache/1.16.0-panel.1/davish", version: "1.16.0-panel.1"},
			reason: serverpanel.ReasonComponentOutdated,
		},
		{
			// The copy that resolved is signed, intact and — in the cache's
			// answer — named by nothing: its manifest carries no version. The
			// floor has nothing to compare, so the answer is the download that
			// replaces it (ADR-st1sy0yd), never the broken-copy reason: a copy
			// whose only defect is an unnamed version is not one to reinstall.
			name:   "a resolved copy with no readable version is answered outdated, not refused",
			cache:  fakeCache{path: "/cache/1.17.3-panel.1/davish", silent: true},
			reason: serverpanel.ReasonComponentOutdated,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			tc.cache.calls = &calls
			locator := serverpanel.Locator{
				Cache:    tc.cache,
				LookPath: fakePath(t, "davish", "/usr/bin/davish"),
			}
			path, reason := locator.Executable()
			if calls != 1 {
				t.Fatalf("%d resolutions, want exactly 1: the path and the version judged beside it must come from one answer", calls)
			}
			if reason != tc.reason {
				t.Fatalf("reason %q, want %q", reason, tc.reason)
			}
			if path != tc.path {
				t.Fatalf("answered with %q, want %q", path, tc.path)
			}
		})
	}
}

// THE FLOOR JUDGES THE ANSWER IT LAUNCHES (nocx-e6kmg.44). The source here
// changes its answer between calls, which is the race the fix is about: an
// install switches `current` after the launcher resolved and before a second
// read would have run. Asked twice, the launcher takes the FIRST copy's path and
// the SECOND copy's version, so one of these cases would launch a copy the floor
// never judged — the older one, in the case that matters.
func TestLocatorJudgesTheCopyItResolvedWhenTheAnswerChanges(t *testing.T) {
	t.Parallel()
	older := copyAnswer{path: "/cache/1.16.0-panel.1/davish", version: "1.16.0-panel.1"}
	newer := copyAnswer{path: "/cache/1.17.3-panel.1/davish", version: "1.17.3-panel.1"}
	for _, tc := range []struct {
		name    string
		answers []copyAnswer
		path    string
		reason  string
	}{
		{
			// The copy installed now is older than the floor and an install is
			// replacing it. The next answer would satisfy the floor, and a
			// launcher that read the version there would run the older bytes.
			name:    "an older copy is refused although the next answer is newer",
			answers: []copyAnswer{older, newer},
			reason:  serverpanel.ReasonComponentOutdated,
		},
		{
			// The mirror image: the newer copy is the one installed, and the
			// older one is what a second read would find after a rollback. The
			// launch follows the resolution, not the stale second answer.
			name:    "a newer copy launches although the next answer is older",
			answers: []copyAnswer{newer, older},
			path:    newer.path,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := &flipSource{answers: tc.answers}
			locator := serverpanel.Locator{
				Cache:    source,
				LookPath: fakePath(t, "davish", "/usr/bin/davish"),
			}
			path, reason := locator.Executable()
			// The outcome first: a launcher that asked twice would answer with
			// the first copy's path and the second copy's version, and these two
			// cases are exactly the ones where that changes the decision.
			if reason != tc.reason {
				t.Fatalf("reason %q, want %q", reason, tc.reason)
			}
			if path != tc.path {
				t.Fatalf("answered with %q, want %q", path, tc.path)
			}
			if source.calls != 1 {
				t.Fatalf("%d resolutions, want 1: a second answer can name another copy", source.calls)
			}
		})
	}
}
