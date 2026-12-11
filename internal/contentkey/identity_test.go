package contentkey

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// THE FIRST START IS THE ONLY RACE, and it used to hand two starts two
// different names: machine.id was created with O_EXCL and written afterwards,
// so a second caller read an empty file, was refused with EEXIST, re-read the
// same emptiness and either failed or minted its own id. Two starts that
// disagree about the name are two generation locks and two derived keys
// (nocx-8y0f5 review), so every property below is about ONE answer and about
// never retiring an id that was not read.
//
// Run with -race: the callers share no memory, only the file, so what the
// detector sees is the goroutines and what the filesystem is asked is the
// agreement between them.
func TestMachineIDConcurrentFirstInitializationNamesOneMachine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.id")

	const callers = 24
	var (
		ids  = make([]string, callers)
		errs = make([]error, callers)
		wg   sync.WaitGroup
	)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ids[i], errs[i] = loadOrMintMachineID(path)
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
		if ids[i] == "" {
			t.Fatalf("caller %d answered an empty id", i)
		}
		if ids[i] != ids[0] {
			t.Fatalf("two starts named the machine differently: %q and %q — they take different locks and derive different keys", ids[0], ids[i])
		}
	}
	published, err := readMintedID(path)
	if err != nil {
		t.Fatalf("read the published id: %v", err)
	}
	if published != ids[0] {
		t.Fatalf("published %q, callers answered %q", published, ids[0])
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("machine.id mode = %o, want 600", perm)
	}
	temporaries, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".machine-id-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temporaries) != 0 {
		t.Errorf("the publication left temporaries behind: %v", temporaries)
	}
}

// The publication itself, with the race taken out: the name is already taken,
// and the answer must be the id that is there — not ours, and not a repair.
func TestPublishMachineIDAnswersTheWinnerAndLeavesItAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.id")
	if err := os.WriteFile(path, []byte("published-id"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := publishMachineID(path, "minted-id")
	if err != nil {
		t.Fatalf("publish over a taken name: %v", err)
	}
	if got != "published-id" {
		t.Fatalf("answered %q, want the published id", got)
	}
	if onDisk, err := os.ReadFile(path); err != nil || string(onDisk) != "published-id" { //nolint:gosec // fixture under t.TempDir
		t.Fatalf("the published file is %q (%v), want it untouched", onDisk, err)
	}
}

// A NAME THAT CANNOT BE READ IS NOT A DAMAGED NAME. Turning every read error
// into "empty" is what would let a repair delete a live id — and with it the
// database's key — over a permission or I/O error (nocx-8y0f5 review). A
// directory at the name is the case a test can arrange without a seam: the
// install is refused, the read fails, and nothing is removed.
func TestPublishMachineIDDoesNotCallAnUnreadableNameDamaged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.id")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	_, err := publishMachineID(path, "minted-id")
	if err == nil {
		t.Fatal("publishing over a directory answered an id")
	}
	if errors.Is(err, errMachineIDDamaged) {
		t.Fatalf("an unreadable name was reported as damaged: %v", err)
	}
	if info, statErr := os.Lstat(path); statErr != nil || !info.IsDir() {
		t.Fatalf("the entry a repair must not touch is gone: %v, %v", info, statErr)
	}

	// And the minting path refuses it the same way rather than deleting it and
	// minting a second name.
	if _, err := loadOrMintMachineID(path); err == nil || errors.Is(err, errMachineIDDamaged) {
		t.Fatalf("loadOrMintMachineID = %v, want a read error", err)
	}
	if info, statErr := os.Lstat(path); statErr != nil || !info.IsDir() {
		t.Fatalf("the unreadable entry was removed: %v, %v", info, statErr)
	}
}

// A zero-length machine.id is what the O_EXCL version could leave when a start
// was killed between create and write. It holds no identity, and refusing it
// would be the same refusal to serve that put the helper out of action
// (nocx-8y0f5): it is retired, once, and the answer is stable from then on.
func TestEmptyMachineIDFileIsReplacedRatherThanRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.id")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	id, err := loadOrMintMachineID(path)
	if err != nil {
		t.Fatalf("an abandoned empty id must not refuse a start: %v", err)
	}
	if id == "" {
		t.Fatal("answered an empty id")
	}
	published, err := readMintedID(path)
	if err != nil {
		t.Fatalf("read the published id: %v", err)
	}
	if published != id {
		t.Fatalf("published %q, answered %q", published, id)
	}
	again, err := loadOrMintMachineID(path)
	if err != nil || again != id {
		t.Fatalf("second start answered %q (%v), want %q", again, err, id)
	}
}

// THE RETIREMENT IS BOUND TO WHAT WAS READ. An unlink is by name, so a repair
// that checked only the name would delete the id another start had already
// published under it: two names, two locks, and a second derived key — the
// sequence the review found (nocx-8y0f5). Here the descriptor is taken first
// and the name is then replaced, which is exactly that window, without a race.
func TestRemoveUnchangedRefusesANameThatMovedOn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "machine.id")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(path, os.O_RDONLY, 0) //nolint:gosec // fixture under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	// Another start repaired first: the same name now holds a published id.
	if renameErr := os.Rename(path, filepath.Join(dir, ".machine-id-old")); renameErr != nil {
		t.Fatal(renameErr)
	}
	if writeErr := os.WriteFile(path, []byte("published-id"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	removed, err := removeUnchanged(path, held)
	if err != nil {
		t.Fatalf("remove an entry this call did not read: %v", err)
	}
	if removed {
		t.Fatal("a published id was removed by a repair that only knew the name")
	}
	if onDisk, err := os.ReadFile(path); err != nil || string(onDisk) != "published-id" { //nolint:gosec // fixture under t.TempDir
		t.Fatalf("the published id is %q (%v), want it intact", onDisk, err)
	}
}

// The other half of the same check: the entry this call DID read, still empty,
// is retired — otherwise the repair would never make progress.
func TestRemoveUnchangedRetiresTheEmptyEntryItRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.id")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(path, os.O_RDONLY, 0) //nolint:gosec // fixture under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	removed, err := removeUnchanged(path, held)
	if err != nil || !removed {
		t.Fatalf("retire the empty entry = %v, %v", removed, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the empty entry is still there: %v", err)
	}
}

// A writer of the OLD kind holds an empty inode it created and writes into it
// after a repair has read it. The size is therefore read again once the name
// has been compared: an inode that has become an identity is not retired.
func TestRemoveUnchangedRefusesAnInodeThatBecameAnIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.id")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(path, os.O_RDONLY, 0) //nolint:gosec // fixture under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	// The legacy writer's own descriptor, into which it writes late.
	writer, err := os.OpenFile(path, os.O_WRONLY, 0o600) //nolint:gosec // fixture under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	if _, writeErr := writer.WriteString(strings.Repeat("a", 32)); writeErr != nil {
		t.Fatal(writeErr)
	}

	removed, err := removeUnchanged(path, held)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if removed {
		t.Fatal("an inode that now holds an identity was retired")
	}
	if onDisk, err := os.ReadFile(path); err != nil || len(onDisk) != 32 { //nolint:gosec // fixture under t.TempDir
		t.Fatalf("the identity is %q (%v), want it intact", onDisk, err)
	}
}
