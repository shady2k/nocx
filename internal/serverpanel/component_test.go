package serverpanel_test

import (
	"errors"
	"os"
	"testing"

	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/update"
)

// fakeCache is the component cache as the locator sees it: one answer, or one
// refusal. The cache's own rules live in internal/update and are tested there.
type fakeCache struct {
	path string
	err  error
}

func (c fakeCache) ResolveCurrent() (string, error) { return c.path, c.err }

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
