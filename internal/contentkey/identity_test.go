package contentkey

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// THE FIRST START IS THE ONLY RACE, and it used to hand two starts two
// different names: machine.id was created with O_EXCL and written afterwards,
// so a second caller read an empty file, was refused with EEXIST, re-read the
// same emptiness and either failed or minted its own id. Two starts that
// disagree about the name are two generation locks and two derived keys
// (nocx-8y0f5 review), so the properties here are "one answer" and "the name
// is never empty", not "no error".
//
// Run with -race: what makes this testable at all is that the callers share
// no memory, only the file, so the race detector sees the goroutines and the
// filesystem is the party that has to be correct.
func TestMachineIDConcurrentFirstInitializationNamesOneMachine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "machine.id")

	const callers = 24
	var (
		ids  = make([]string, callers)
		errs = make([]error, callers)
		wg   sync.WaitGroup
	)
	// The reader's side of the finding: a start that arrives while another one
	// publishes must see the name ABSENT or WHOLE, never half of it.
	stop := make(chan struct{})
	var sawEmpty atomic.Bool
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if b, err := os.ReadFile(path); err == nil && len(b) == 0 { //nolint:gosec // fixture under t.TempDir
				sawEmpty.Store(true)
			}
		}
	}()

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
	close(stop)
	<-watched

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if sawEmpty.Load() {
		t.Fatal("a concurrent reader saw the published name empty — the id was visible before it was written")
	}
	for i, id := range ids {
		if id == "" {
			t.Fatalf("caller %d answered an empty id", i)
		}
		if id != ids[0] {
			t.Fatalf("two starts named the machine differently: %q and %q — they take different locks and derive different keys", ids[0], id)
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
	temporaries, err := filepath.Glob(filepath.Join(dir, ".machine-id-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temporaries) != 0 {
		t.Errorf("the publication left temporaries behind: %v", temporaries)
	}
}

// A zero-length machine.id is what the O_EXCL version could leave when a start
// was killed between create and write. It holds no identity, and refusing it
// would be the same refusal to serve that put the helper out of action
// (nocx-8y0f5): it is replaced, once, and the answer is stable from then on.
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
