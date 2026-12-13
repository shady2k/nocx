package update

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newCache(t *testing.T, f componentFixture) ComponentCache {
	t.Helper()
	return ComponentCache{
		Dir:      filepath.Join(t.TempDir(), "panel"),
		Keys:     []ManifestKey{f.pub},
		Protocol: f.protocol,
		Artifact: f.id,
	}
}

// stageAndActivate is the installer's happy path, spelled once.
func stageAndActivate(t *testing.T, c ComponentCache, f componentFixture, version string) {
	t.Helper()
	stage, err := c.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	f.writeVersionDir(t, stage)
	if err := c.Activate(stage, version); err != nil {
		t.Fatalf("activate %s: %v", version, err)
	}
}

func TestComponentCacheActivateAndResolve(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.3")

	path, err := c.Resolve("1.2.3")
	if err != nil {
		t.Fatalf("resolve an activated copy: %v", err)
	}
	if path != filepath.Join(c.Dir, "1.2.3", ComponentBinary) {
		t.Fatalf("resolved %q", path)
	}
}

// A copy activated correctly and then changed on disk must not launch. The
// failure also MOVES the copy: a cache that keeps offering the same broken
// directory makes every launch fail for the same reason with no way forward.
func TestComponentCacheResolveQuarantinesTamperedCopy(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.3")

	path, err := c.Resolve("1.2.3")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := os.WriteFile(path, []byte("somebody-else's-binary"), 0o600); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := c.Resolve("1.2.3"); err == nil {
		t.Fatal("a tampered copy was accepted")
	}
	if _, statErr := os.Lstat(filepath.Join(c.Dir, "1.2.3")); !os.IsNotExist(statErr) {
		t.Fatalf("the tampered copy is still in place: %v", statErr)
	}
	rejected, globErr := filepath.Glob(filepath.Join(c.Dir, rejectedPrefix+"*"))
	if globErr != nil || len(rejected) != 1 {
		t.Fatalf("quarantine: %v %v", rejected, globErr)
	}
	// And the quarantine is not something a launch can pick up as a version.
	if _, err := c.Resolve(filepath.Base(rejected[0])); err == nil {
		t.Fatal("a quarantined copy resolved as a version")
	}
}

func TestComponentCacheRefusesASymlinkedManifest(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stage, err := c.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	f.writeVersionDir(t, stage)
	manifest := filepath.Join(stage, ComponentManifest)
	if err := os.Remove(manifest); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := os.Symlink(f.binary, manifest); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := c.Activate(stage, "1.2.3"); err == nil {
		t.Fatal("a staging directory whose manifest is a symlink was activated")
	}
}

// An activated version is immutable: a second install of the same version must
// not replace bytes a panel may already have been launched from.
func TestComponentCacheRefusesToReplaceAnActivatedVersion(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.3")
	stage, err := c.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	f.writeVersionDir(t, stage)
	if err := c.Activate(stage, "1.2.3"); err == nil {
		t.Fatal("a second activation of 1.2.3 replaced the installed copy")
	}
	if _, err := c.Resolve("1.2.3"); err != nil {
		t.Fatalf("the first copy did not survive the refused second activation: %v", err)
	}
}

func TestComponentCacheRefusesAVersionThatIsAPath(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stage, err := c.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	f.writeVersionDir(t, stage)
	for _, version := range []string{"", ".", "..", "1/2", "../escape"} {
		if err := c.Activate(stage, version); err == nil {
			t.Fatalf("version %q was accepted as a directory name", version)
		}
		if _, err := c.Resolve(version); err == nil {
			t.Fatalf("version %q resolved", version)
		}
	}
}

func TestComponentCacheRefusesAStagingDirectoryOutsideItsRoot(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	outside, err := os.MkdirTemp("", "elsewhere-")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	f.writeVersionDir(t, outside)
	if err := c.Activate(outside, "1.2.3"); err == nil {
		t.Fatal("a directory outside the cache was activated")
	}
}

// A download interrupted by a killed process leaves a staging directory; the
// next start sweeps it and the activated copy stays launchable.
func TestComponentCacheSweepRemovesStagingAndKeepsActivated(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.3")

	leftover, err := c.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "partial"), []byte("half"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := c.Sweep(); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, statErr := os.Lstat(leftover); !os.IsNotExist(statErr) {
		t.Fatalf("the stale staging directory survived the sweep: %v", statErr)
	}
	if _, err := c.Resolve("1.2.3"); err != nil {
		t.Fatalf("the sweep removed the activated copy: %v", err)
	}
}

func TestComponentCacheSweepKeepsAFreshQuarantine(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.3")
	path, err := c.Resolve("1.2.3")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := c.Resolve("1.2.3"); err == nil {
		t.Fatalf("tampered copy resolved")
	}
	rejected, _ := filepath.Glob(filepath.Join(c.Dir, rejectedPrefix+"*"))
	if len(rejected) != 1 {
		t.Fatalf("quarantine: %v", rejected)
	}
	if err := c.Sweep(); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, statErr := os.Lstat(rejected[0]); statErr != nil {
		t.Fatalf("a fresh quarantine was swept away, so nobody can ask why the panel broke: %v", statErr)
	}

	// A day later it is gone, so a broken disk does not grow a pile.
	c.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if err := c.Sweep(); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, statErr := os.Lstat(rejected[0]); !os.IsNotExist(statErr) {
		t.Fatalf("the old quarantine survived: %v", statErr)
	}
}

func TestComponentCacheWithoutAKeyRefusesEverything(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	c.Keys = nil
	if _, err := c.Stage(); err == nil {
		t.Fatal("a cache with no pinned key produced a staging directory")
	}
	if _, err := c.Resolve("1.2.3"); err == nil {
		t.Fatal("a cache with no pinned key resolved a copy")
	}
}

// The marker is the only answer to "which copy is installed", so it must never
// name a version that is not there and must never be written before its
// version is activated.
func TestComponentCacheCurrentNamesOnlyAnActivatedVersion(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	if version, err := c.Current(); err != nil || version != "" {
		t.Fatalf("an empty cache named %q (%v); want nothing", version, err)
	}
	if _, _, err := c.ResolveCurrent(); !errors.Is(err, ErrNoComponent) {
		t.Fatalf("an empty cache resolved a component: %v", err)
	}

	stage, err := c.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	f.writeVersionDir(t, stage)
	if version, curErr := c.Current(); curErr != nil || version != "" {
		t.Fatalf("a staging directory became current: %q (%v)", version, curErr)
	}
	if actErr := c.Activate(stage, "1.2.3"); actErr != nil {
		t.Fatalf("activate: %v", actErr)
	}
	if version, curErr := c.Current(); curErr != nil || version != "1.2.3" {
		t.Fatalf("current %q (%v), want 1.2.3", version, curErr)
	}
	path, resolved, err := c.ResolveCurrent()
	if err != nil {
		t.Fatalf("resolve current: %v", err)
	}
	if path != filepath.Join(c.Dir, "1.2.3", ComponentBinary) {
		t.Fatalf("resolved %q", path)
	}
	if resolved != "1.2.3" {
		t.Fatalf("the resolution named version %q beside a path for 1.2.3", resolved)
	}
}

// A version removed from under the marker is not silently substituted: the
// answer is "nothing installed", which the panel turns into an offer, rather
// than a launch of some other copy.
func TestComponentCacheResolveCurrentRefusesAMarkerWithoutItsVersion(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.3")
	if err := os.RemoveAll(filepath.Join(c.Dir, "1.2.3")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, _, err := c.ResolveCurrent(); err == nil {
		t.Fatal("a marker naming a missing version resolved")
	}
}

// THE IDENTITY THE FLOOR RESTS ON IS THE SIGNED MANIFEST'S (nocx-e6kmg.44).
// The marker and the directory name are the cache saying which copy it MEANT;
// the manifest is the publisher proving which copy this is, and only the second
// is evidence. A resolution that answers the directory's name would compare the
// floor with something nobody signed, so both are made to disagree here: the
// copy activated at `1.2.2` carries a manifest for `1.2.3`, and the answer must
// name 1.2.3 while pointing at the 1.2.2 directory it verified.
func TestComponentCacheResolveCurrentNamesTheSignedVersion(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.2")

	path, version, err := c.ResolveCurrent()
	if err != nil {
		t.Fatalf("resolve current: %v", err)
	}
	if version != "1.2.3" {
		t.Fatalf("resolved version %q, want the signed manifest's 1.2.3", version)
	}
	if path != filepath.Join(c.Dir, "1.2.2", ComponentBinary) {
		t.Fatalf("resolved %q, want the binary in the verified 1.2.2 directory", path)
	}
}

// THE PATH AND THE VERSION NAME ONE COPY (nocx-e6kmg.44). An install can switch
// the marker at any moment, and the launcher compares the version with its floor
// and then starts the binary: read as two answers, those can be about two
// different copies, and the floor then guards bytes that never run. One
// resolution answers both, and both move together with the marker.
func TestComponentCacheResolveCurrentNamesTheCopyItVerified(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.2")
	stageAndActivate(t, c, f, "1.2.3")

	// The marker names the older copy although a newer one is installed: the
	// answer is the older copy's path with the older copy's version, not the
	// newer version a directory listing would offer.
	if err := c.writeCurrent("1.2.2"); err != nil {
		t.Fatalf("write current: %v", err)
	}
	path, version, err := c.ResolveCurrent()
	if err != nil {
		t.Fatalf("resolve current: %v", err)
	}
	if path != filepath.Join(c.Dir, "1.2.2", ComponentBinary) {
		t.Fatalf("resolved %q for version %q, want the 1.2.2 copy", path, version)
	}

	// Switching the marker moves the path and the version together, which is the
	// property the launcher's floor rests on.
	if writeErr := c.writeCurrent("1.2.3"); writeErr != nil {
		t.Fatalf("write current: %v", writeErr)
	}
	path, version, err = c.ResolveCurrent()
	if err != nil {
		t.Fatalf("resolve current: %v", err)
	}
	if version != "1.2.3" {
		t.Fatalf("resolved version %q, want 1.2.3", version)
	}
	if path != filepath.Join(c.Dir, version, ComponentBinary) {
		t.Fatalf("resolved %q for version %q", path, version)
	}
}

// A COPY THAT NAMES NO VERSION IS ANSWERED, NOT REFUSED (ADR-st1sy0yd,
// nocx-e6kmg.44). Its signature, its protocol and its hash all pass; the one
// thing it cannot do is answer the build's floor. That question belongs to the
// launcher, which answers "outdated" and offers the signed download that
// replaces the copy. A cache that refused here instead would turn that into a
// failed copy: the panel would draw "Needs reinstall" for bytes that are intact,
// and a build with no floor at all would refuse what it has no channel to
// replace.
func TestComponentCacheAnswersACopyThatNamesNoVersion(t *testing.T) {
	f := newVersionlessComponentFixture(t, []byte("panel-binary"))
	c := newCache(t, f)
	stageAndActivate(t, c, f, "1.2.3")

	path, version, err := c.ResolveCurrent()
	if err != nil {
		t.Fatalf("a signed copy whose manifest names no version was refused: %v", err)
	}
	if path != filepath.Join(c.Dir, "1.2.3", ComponentBinary) {
		t.Fatalf("resolved %q, want the verified 1.2.3 binary", path)
	}
	if version != "" {
		t.Fatalf("resolved version %q, want the empty version its manifest carries", version)
	}

	// Resolve answers the same copy for a caller that names the version. It
	// carries no floor, so it reports the empty version rather than inventing
	// one — the difference between "no version" and this directory's name is
	// exactly what a launch must not paper over.
	named, err := c.Resolve("1.2.3")
	if err != nil {
		t.Fatalf("resolve a versionless copy by its directory name: %v", err)
	}
	if named != path {
		t.Fatalf("resolve answered %q, ResolveCurrent %q", named, path)
	}
}
