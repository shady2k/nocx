package shellintegration

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func plantLegacyScripts(t *testing.T, home string) map[string][]byte {
	t.Helper()
	// Use the production installer for the gates, never a second spelling.
	if err := New(testLogger()).EnsureInstalled(home); err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for rc := range rcGate {
		// #nosec G304 -- disposable home plus production-owned rc filename.
		data, err := os.ReadFile(filepath.Join(home, rc))
		if err != nil {
			t.Fatal(err)
		}
		before[rc] = data
	}
	for name := range scripts {
		if err := os.WriteFile(filepath.Join(home, dirName, name), []byte("# previous integration generation\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return before
}

func TestRemotePublishNeutralisesLegacyScriptsWithoutEditingStartup(t *testing.T) {
	for _, overPipe := range []bool{false, true} {
		t.Run(map[bool]string{false: "sftp", true: "pipe"}[overPipe], func(t *testing.T) {
			home := t.TempDir()
			before := plantLegacyScripts(t, home)
			s := New(testLogger())
			publish := s.EnsureInstalledRemote
			if overPipe {
				publish = s.EnsureInstalledOverPipe
			}
			for attempt := 0; attempt < 2; attempt++ {
				// Replant after the first publish: the current manifest must not
				// cause retirement to be skipped on the next connection.
				if attempt != 0 {
					plantLegacyScripts(t, home)
				}
				if err := publish(context.Background(), NewOSFS(), home); err != nil {
					t.Fatal(err)
				}
				manifest := readManifestT(t, filepath.Join(home, dirName))
				for name := range scripts {
					data := readFileT(t, filepath.Join(home, dirName, name))
					if string(data) != legacyRetirementStub(manifest.Generation) {
						t.Fatalf("legacy target is not the provenance-bearing inert stub: %s", name)
					}
				}
				for rc, want := range before {
					if string(readFileT(t, filepath.Join(home, rc))) != string(want) {
						t.Fatalf("startup changed: %s", rc)
					}
				}
			}
		})
	}
}

func TestRemoteRetirementNeverExposesPartialScript(t *testing.T) {
	for _, operation := range []string{"lstat", "readfile", "create", "write", "sync", "close", "rename", "syncdir"} {
		t.Run(operation, func(t *testing.T) {
			home := t.TempDir()
			plantLegacyScripts(t, home)
			root := filepath.Join(home, dirName)
			s := New(testLogger())
			if _, err := NewPublisher(testLogger(), NewOSFS(), root).Publish(launchBundle(s.agentNames())); err != nil {
				t.Fatal(err)
			}
			generation := readManifestT(t, root).Generation
			faults := newFaultFS(NewOSFS())
			fsys := &retirementFaultFS{
				FS: faults, faults: faults, operation: operation,
				target: filepath.Join(root, "shell-integration.bash"),
			}
			if err := s.EnsureInstalledRemote(context.Background(), fsys, home); !errors.Is(err, errInjected) {
				t.Fatalf("fault not surfaced: %v", err)
			}
			for name := range scripts {
				data := string(readFileT(t, filepath.Join(root, name)))
				if data != "# previous integration generation\n" && data != legacyRetirementStub(generation) {
					t.Fatalf("partial legacy target after %s failure", operation)
				}
			}
			// Any failed retirement can be retried, with no broken live file.
			if err := s.EnsureInstalledRemote(context.Background(), NewOSFS(), home); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(filepath.Join(root, tmpName))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("retirement left staging residue: %d entries", len(entries))
			}
		})
	}
}

func TestRemoteRetirementRefusesSymlinksAndNonRegularTargets(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory", true: "symlink"}[symlink], func(t *testing.T) {
			home := t.TempDir()
			plantLegacyScripts(t, home)
			root := filepath.Join(home, dirName)
			target := filepath.Join(root, "shell-integration.zsh")
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "untouched")
			if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
				t.Fatal(err)
			}
			if symlink {
				if err := os.Symlink(outside, target); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := New(testLogger()).EnsureInstalledRemote(context.Background(), NewOSFS(), home); err == nil {
				t.Fatal("unsafe legacy target accepted")
			}
			if string(readFileT(t, outside)) != "untouched" {
				t.Fatal("followed the legacy symlink")
			}
		})
	}
}

func TestInjectedStartupReservesLegacyLatch(t *testing.T) {
	for _, kind := range []ShellKind{ShellBash, ShellZsh} {
		t.Run(string(kind), func(t *testing.T) {
			shell := requireShell(t, string(kind))
			home := t.TempDir()
			if err := New(testLogger()).EnsureInstalled(home); err != nil {
				t.Fatal(err)
			}
			name := "shell-integration." + string(kind)
			// A hostile old body after the historical latch proves it never
			// gets past that guard, even if publish could not neutralise it.
			old := "if [[ -n \"${__nocx_loaded:-}\" ]]; then return; fi\nprintf 'STALE_LOADER_ACTIVE\\n'\n"
			if err := os.WriteFile(filepath.Join(home, dirName, name), []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			var arg string
			outer := "/bin/sh"
			opts := LaunchOptions{SessionID: "reserved-loader", Enhanced: true}
			if kind == ShellBash {
				rc, err := LocalBashRcfile(opts)
				if err != nil {
					t.Fatal(err)
				}
				arg = bashArgFor(rc)
				outer = shell
			} else {
				arg = zshArgFor(zshRcfile(launcherEnvBlock(opts), zshScript, ""))
			}
			out := runLauncherOnPTY(t, outer, arg, []string{"HOME=" + home, "ZDOTDIR=" + home, "SHELL=" + shell, "NOCX_SHELL_INTEGRATION=1"}, `printf 'CURRENT_LOADER[%s]\n' "$__nocx_script_version"`, "exit")
			if strings.Contains(out, "STALE_LOADER_ACTIVE") {
				t.Fatal("installer loader ran during injected startup")
			}
			if !strings.Contains(out, "CURRENT_LOADER["+version+"]") {
				t.Fatal("injected shell never reached its first command")
			}
		})
	}
}

// Keep the absence contract explicit: publishing a fresh remote home must
// not create installer targets for a gate that never existed.
func TestRemotePublishDoesNotInventLegacyTargets(t *testing.T) {
	home := t.TempDir()
	if err := New(testLogger()).EnsureInstalledRemote(context.Background(), NewOSFS(), home); err != nil {
		t.Fatal(err)
	}
	for name := range scripts {
		if _, err := os.Lstat(filepath.Join(home, dirName, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("legacy target invented: %s (%v)", name, err)
		}
	}
}

func TestInjectedBashStartupPreservesUserExitTrap(t *testing.T) {
	bash := requireShell(t, "bash")
	home := t.TempDir()
	trapped := filepath.Join(home, "quoted ' exit-trap-ran")
	// All shell-quote classes must survive Bash's trap -p declaration and
	// our capture without expanding variables or executing the body early.
	want := `single' double" backslash\ literal$HOME`
	body := "printf '%s' " + ShellQuote(want) + " > " + ShellQuote(trapped)
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("trap "+ShellQuote(body)+" EXIT\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, err := LocalBashRcfile(LaunchOptions{Enhanced: true, SessionID: "preserved-trap"})
	if err != nil {
		t.Fatal(err)
	}
	beforeExit := "if [[ -e " + ShellQuote(trapped) + " ]]; then printf 'TRAP_STATE_%s\\n' EARLY; else printf 'TRAP_STATE_%s\\n' UNRUN; fi"
	out := runLauncherOnPTY(t, bash, bashArgFor(rc), []string{"HOME=" + home, "TMPDIR=" + t.TempDir()}, beforeExit, "exit")
	if !strings.Contains(out, "TRAP_STATE_UNRUN") || strings.Contains(out, "TRAP_STATE_EARLY") {
		t.Fatal("user exit trap ran during capture rather than at exit")
	}
	if string(readFileT(t, trapped)) != want {
		t.Fatal("reserved legacy latch erased user exit trap")
	}
}

func TestWarmRemotePublishRechecksDiskUnderOneLock(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	root := filepath.Join(home, dirName)
	s := New(testLogger())
	if err := s.EnsureInstalledRemote(ctx, NewOSFS(), home); err != nil {
		t.Fatal(err)
	}

	fsys := &retirementLockFS{FS: NewOSFS(), t: t, root: root}
	if err := s.EnsureInstalledRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	if fsys.locks != 1 {
		t.Fatalf("current remote tree acquired %d locks, want one", fsys.locks)
	}

	launch := filepath.Join(root, launchName)
	// #nosec G306 -- the executable carrier keeps its published mode.
	if err := os.WriteFile(launch, []byte("outdated"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureInstalledRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	if fsys.locks != 2 {
		t.Fatalf("repair acquired %d locks in total, want two", fsys.locks)
	}
	want, _ := launchBundle(s.agentNames()).file(launchName)
	// #nosec G304 -- fixed file under the test home.
	if got, err := os.ReadFile(launch); err != nil || string(got) != string(want.Data) {
		t.Fatalf("repair left different launch bytes (read error: %v)", err)
	}

	residue := filepath.Join(root, tmpName, "manifest-abandoned")
	if err := os.WriteFile(residue, []byte("incomplete"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureInstalledRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	if fsys.locks != 3 {
		t.Fatalf("cleaning staging residue acquired %d locks in total, want three", fsys.locks)
	}
	if _, err := os.Lstat(residue); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staging residue should be swept under the lock, stat error: %v", err)
	}
}

func TestWarmRemotePublishExcludesUninstallWhileReadingManifest(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	root := filepath.Join(home, dirName)
	disk := NewOSFS()
	s := New(testLogger())
	if err := s.EnsureInstalledRemote(ctx, disk, home); err != nil {
		t.Fatal(err)
	}

	blocked := errors.New("uninstall reached the publisher's lock")
	contender := &uninstallContenderFS{
		FS: disk, lock: filepath.Join(root, lockName), blocked: blocked,
	}
	var attempted bool
	var uninstallErr error
	reader := &manifestInterleaveFS{
		FS: disk, manifest: filepath.Join(root, manifestName),
		afterRead: func() {
			attempted = true
			_, _, uninstallErr = s.UninstallRemote(ctx, contender, home)
		},
	}
	if err := s.EnsureInstalledRemote(ctx, reader, home); err != nil {
		t.Fatal(err)
	}
	if !attempted || !errors.Is(uninstallErr, blocked) {
		t.Errorf("uninstall while the warm check was in flight: attempted=%v, err=%v; want blocked", attempted, uninstallErr)
	}
	verified, err := NewPublisher(testLogger(), disk, root).Verify()
	if err != nil || !verified.Installed {
		t.Fatalf("warm publish succeeded without an installed bundle: %+v, %v", verified, err)
	}
	if _, _, err := s.UninstallRemote(ctx, contender, home); err != nil {
		t.Fatalf("uninstall after publish released the lock: %v", err)
	}
}

type manifestInterleaveFS struct {
	FS
	manifest  string
	afterRead func()
}

func (f *manifestInterleaveFS) ReadFile(path string) ([]byte, error) {
	data, err := f.FS.ReadFile(path)
	if err == nil && path == f.manifest && f.afterRead != nil {
		afterRead := f.afterRead
		f.afterRead = nil
		afterRead()
	}
	return data, err
}

type uninstallContenderFS struct {
	FS
	lock    string
	blocked error
}

func (f *uninstallContenderFS) Lstat(path string) (fs.FileInfo, error) {
	info, err := f.FS.Lstat(path)
	// Stop the contender at the first held lock, before its stale-lock
	// backoff, so the fixture can complete the read without a timer.
	if path == f.lock && err == nil {
		return nil, f.blocked
	}
	return info, err
}

func TestWarmRemotePublishWithRetiredLegacyScriptsTakesOneLock(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	root := filepath.Join(home, dirName)
	plantLegacyScripts(t, home)
	s := New(testLogger())
	if err := s.EnsureInstalledRemote(ctx, NewOSFS(), home); err != nil {
		t.Fatal(err)
	}
	want := legacyRetirementStub(readManifestT(t, root).Generation)
	for name := range scripts {
		if got := string(readFileT(t, filepath.Join(root, name))); got != want {
			t.Fatalf("legacy target %s was not retired", name)
		}
	}

	fsys := &retirementLockFS{FS: NewOSFS(), t: t, root: root}
	if err := s.EnsureInstalledRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	if fsys.locks != 1 || fsys.staged != 0 {
		t.Fatalf("warm publish with retired scripts: locks=%d, replacements=%d; want one lock and no replacements", fsys.locks, fsys.staged)
	}
}

func TestRemotePublishChecksGenerationAndUninstall(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	fsys := NewOSFS()
	agents := shippedAgentNames()
	s := New(testLogger(), WithAgentNames(func() []string { return agents }))
	if err := s.EnsureInstalledRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, dirName)
	first := readManifestT(t, root).Generation
	agents = nil
	if err := s.EnsureInstalledRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	want := launchBundle(s.agentNames()).generation()
	if got := readManifestT(t, root).Generation; got != want || got == first {
		t.Fatalf("generation after changing agents = %q, want %q distinct from %q", got, want, first)
	}
	if _, _, err := s.UninstallRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureInstalledRemote(ctx, fsys, home); err != nil {
		t.Fatal(err)
	}
	if got := readManifestT(t, root).Generation; got != want {
		t.Fatalf("generation after reinstall = %q, want %q", got, want)
	}
}

// A retirement temp belongs to the publisher's staging directory. Hold its
// lock across the write/rename interval so a concurrent publish cannot sweep
// the temp while it is still live.
func TestRemoteRetirementHoldsPublisherLock(t *testing.T) {
	home := t.TempDir()
	plantLegacyScripts(t, home)
	root := filepath.Join(home, dirName)
	s := New(testLogger())
	fsys := &retirementLockFS{FS: NewOSFS(), t: t, root: root}
	if err := s.EnsureInstalledRemote(context.Background(), fsys, home); err != nil {
		t.Fatal(err)
	}
	if fsys.staged != len(scripts) {
		t.Fatalf("checked %d replacements, want %d", fsys.staged, len(scripts))
	}
}

type retirementLockFS struct {
	FS
	t      *testing.T
	root   string
	staged int
	locks  int
}

func (f *retirementLockFS) Mkdir(path string, mode os.FileMode) error {
	if err := f.FS.Mkdir(path, mode); err != nil {
		return err
	}
	if path == filepath.Join(f.root, lockName) {
		f.locks++
	}
	return nil
}

func (f *retirementLockFS) Rename(src, dst string) error {
	if strings.HasPrefix(filepath.Base(src), "retired-") {
		if _, err := f.FS.Lstat(filepath.Join(f.root, lockName)); err != nil {
			f.t.Fatal("retirement staging is exposed to concurrent publish cleanup")
		}
		f.staged++
	}
	return f.FS.Rename(src, dst)
}

// Arm when retirement rechecks its first legacy target under the lock.
// Lock acquisition's nonce write must not consume a replacement fault.
type retirementFaultFS struct {
	FS
	faults    *faultFS
	operation string
	target    string
	armed     bool
}

func (f *retirementFaultFS) Lstat(path string) (fs.FileInfo, error) {
	if path == f.target && !f.armed {
		if _, err := f.FS.Lstat(filepath.Join(filepath.Dir(path), lockName)); err == nil {
			f.armed = true
			f.faults.setFault(f.operation, f.faults.counts[f.operation]+1, errInjected)
		}
	}
	return f.FS.Lstat(path)
}
