package contentkey

import (
	"errors"
	"os"
	"path/filepath"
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
			ids[i], errs[i] = loadOrMintMachineID(path, readMintedID)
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
	if _, err := loadOrMintMachineID(path, readMintedID); err == nil || errors.Is(err, errMachineIDDamaged) {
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

	id, err := loadOrMintMachineID(path, readMintedID)
	if err != nil {
		t.Fatalf("an abandoned empty id must not refuse a start: %v", err)
	}
	if id == "" {
		t.Fatal("answered an empty id")
	}
	lockPath := path + ".lock"
	lock, err := os.Stat(lockPath)
	if err != nil {
		t.Fatalf("the repair did not leave a persistent lock: %v", err)
	}
	published, err := readMintedID(path)
	if err != nil {
		t.Fatalf("read the published id: %v", err)
	}
	if published != id {
		t.Fatalf("published %q, answered %q", published, id)
	}
	again, err := loadOrMintMachineID(path, readMintedID)
	if err != nil || again != id {
		t.Fatalf("second start answered %q (%v), want %q", again, err, id)
	}
	sameLock, err := os.Stat(lockPath)
	if err != nil || !os.SameFile(lock, sameLock) {
		t.Fatalf("second start did not keep the lock inode: %v", err)
	}
}

func TestMachineIDReadFailurePreservesPublishedIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.id")
	const published = "published-id"
	if err := os.WriteFile(path, []byte(published), 0o600); err != nil {
		t.Fatal(err)
	}

	readErr := errors.New("machine-id read failed")
	id, err := loadOrMintMachineID(path, func(name string) (string, error) {
		if name != path {
			t.Fatalf("read %q, want %q", name, path)
		}
		return "", readErr
	})
	if id != "" || !errors.Is(err, readErr) {
		t.Fatalf("load or mint after read failure = %q, %v", id, err)
	}
	id, err = loadOrMintMachineID(path, readMintedID)
	if err != nil || id != published {
		t.Fatalf("after read failure, identity = %q, %v, want %q", id, err, published)
	}
}
