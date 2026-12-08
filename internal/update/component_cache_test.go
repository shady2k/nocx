package update

import (
	"crypto/ed25519"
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
		Keys:     []ed25519.PublicKey{f.pub},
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
	if got := c.Versions(); len(got) != 1 || got[0] != "1.2.3" {
		t.Fatalf("versions %v", got)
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
	if err := os.WriteFile(path, []byte("somebody-else's-binary"), 0o700); err != nil {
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
	if err := os.WriteFile(path, []byte("tampered"), 0o700); err != nil {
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
	if _, err := c.ResolveCurrent(); !errors.Is(err, ErrNoComponent) {
		t.Fatalf("an empty cache resolved a component: %v", err)
	}

	stage, err := c.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	f.writeVersionDir(t, stage)
	if version, err := c.Current(); err != nil || version != "" {
		t.Fatalf("a staging directory became current: %q (%v)", version, err)
	}
	if err := c.Activate(stage, "1.2.3"); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if version, err := c.Current(); err != nil || version != "1.2.3" {
		t.Fatalf("current %q (%v), want 1.2.3", version, err)
	}
	path, err := c.ResolveCurrent()
	if err != nil {
		t.Fatalf("resolve current: %v", err)
	}
	if path != filepath.Join(c.Dir, "1.2.3", ComponentBinary) {
		t.Fatalf("resolved %q", path)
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
	if _, err := c.ResolveCurrent(); err == nil {
		t.Fatal("a marker naming a missing version resolved")
	}
}
