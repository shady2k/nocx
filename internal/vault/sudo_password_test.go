package vault

import (
	"errors"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/storage"
)

func TestSudoPasswordMaterialRequiresMatchingBindingAndCurrentApproval(t *testing.T) {
	ctx := t.Context()
	provider := newTestProvider(ProviderSystem)
	v, store, _ := testVault(t, provider)
	mustSetup(t, v, "test-pass")
	binding := SudoBinding{Host: "SSH.example.test", Port: 2222, Account: "deploy"}
	login, err := v.CreateNamed(ctx, credential.NewSecret("login fixture"), SecretMeta{Kind: KindPassword})
	if err != nil {
		t.Fatal(err)
	}
	legacy, _, err := loadDocument(store)
	if err != nil || legacy.Version != 2 || legacy.Secrets[0].SudoBinding != nil {
		t.Fatalf("ordinary password document: version=%d err=%v", legacy.Version, err)
	}
	id, err := v.CreateNamed(ctx, credential.NewSecret("sudo fixture"),
		SecretMeta{Kind: KindSudoPassword, SudoBinding: &binding})
	if err != nil {
		t.Fatal(err)
	}
	binding.Host = "ssh.example.test"
	if _, duplicateErr := v.CreateNamed(ctx, credential.NewSecret("duplicate"),
		SecretMeta{Kind: KindSudoPassword, SudoBinding: &binding}); !errors.Is(duplicateErr, ErrSudoBindingConflict) {
		t.Fatalf("duplicate binding: %v", duplicateErr)
	}
	doc, _, err := loadDocument(store)
	record, ok := recordFor(doc.Secrets, id)
	if err != nil || doc.Version != 3 || !ok || record.SudoBinding == nil || *record.SudoBinding != binding {
		t.Fatalf("bound password document: version=%d record=%+v err=%v", doc.Version, record, err)
	}
	if _, _, err := loadDocumentVersion(store, 2); !errors.Is(err, storage.ErrVersionTooNew) {
		t.Fatalf("old reader accepted the bound document: %v", err)
	}
	approval, ok := v.SudoPasswordCandidate(binding)
	if !ok {
		t.Fatal("no approval candidate for the exact binding")
	}
	if _, resolved := v.ResolveCredentialRow(RowFor(id), nil); resolved {
		t.Fatal("sudo password row resolved for an SSH credential binding")
	}
	if got, resolved := v.ResolveCredentialRow(RowFor(login), nil); !resolved || got != login {
		t.Fatal("existing password row could not be bound to an SSH profile")
	}
	wrongPort := binding
	wrongPort.Port++
	wrongAccount := binding
	wrongAccount.Account = "root"
	for _, other := range []SudoBinding{wrongPort, wrongAccount} {
		if _, found := v.SudoPasswordCandidate(other); found {
			t.Fatalf("unexpected approval candidate for %+v", other)
		}
	}
	var reads int
	provider.getHook = func() { reads++ }
	if _, err := v.Get(ctx, id); !errors.Is(err, ErrSecretNotFound) || reads != 0 {
		t.Fatalf("generic read: provider reads=%d err=%v", reads, err)
	}
	if _, err := v.GetSudoPassword(ctx, approval, wrongPort); !errors.Is(err, ErrSecretNotFound) || reads != 0 {
		t.Fatalf("wrong port: provider reads=%d err=%v", reads, err)
	}
	if _, err := v.Get(ctx, login); err != nil {
		t.Fatal(err)
	}
	if _, err := v.GetSudoPassword(ctx, approval, binding); err != nil || reads != 2 {
		t.Fatalf("authorized read: provider reads=%d err=%v", reads, err)
	}
	if err := v.ReplaceSecret(ctx, RowFor(id), credential.NewSecret("rotated fixture"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := v.GetSudoPassword(ctx, approval, binding); !errors.Is(err, ErrSecretNotFound) || reads != 2 {
		t.Fatalf("stale confirmation after rotation: provider reads=%d err=%v", reads, err)
	}
	fresh, ok := v.SudoPasswordCandidate(binding)
	if !ok {
		t.Fatal("rotation lost the binding")
	}
	if _, err := v.GetSudoPassword(ctx, fresh, binding); err != nil || reads != 3 {
		t.Fatalf("fresh confirmation: provider reads=%d err=%v", reads, err)
	}
}

func TestSudoPasswordReadRejectsRotationDuringProviderAccess(t *testing.T) {
	ctx := t.Context()
	provider := newTestProvider(ProviderSystem)
	v, _, _ := testVault(t, provider)
	mustSetup(t, v, "test-pass")
	binding := SudoBinding{Host: "ssh.example.test", Port: 22, Account: "deploy"}
	id, err := v.CreateNamed(ctx, credential.NewSecret("before rotation"),
		SecretMeta{Kind: KindSudoPassword, SudoBinding: &binding})
	if err != nil {
		t.Fatal(err)
	}
	approval, ok := v.SudoPasswordCandidate(binding)
	if !ok {
		t.Fatal("no approval candidate")
	}
	enteredGet := make(chan struct{})
	finishGet := make(chan struct{})
	release := sync.OnceFunc(func() { close(finishGet) })
	defer release()
	provider.getHook = func() {
		close(enteredGet)
		<-finishGet
	}
	result := make(chan error, 1)
	go func() {
		_, err := v.GetSudoPassword(ctx, approval, binding)
		result <- err
	}()
	select {
	case <-enteredGet:
	case err := <-result:
		t.Fatalf("approved read failed before provider access: %v", err)
	}
	if err := v.ReplaceSecret(ctx, RowFor(id), credential.NewSecret("after rotation"), nil); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-result; !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("provider result released after rotation: %v", err)
	}
}

// The endpoint lookup is what the remote dialog asks. It offers a row only
// when exactly one sudo password is bound to the live route, returns that
// row's own account as the expectation to confirm, and reads nothing.
func TestSudoPasswordForEndpointOffersOnlyAnUnambiguousRow(t *testing.T) {
	provider := newTestProvider(ProviderSystem)
	v, _, _ := testVault(t, provider)
	mustSetup(t, v, "test-pass")
	binding := SudoBinding{Host: "SSH.Example.test", Port: 2222, Account: "deploy"}
	if _, err := v.CreateNamed(t.Context(), credential.NewSecret("sudo fixture"),
		SecretMeta{Kind: KindSudoPassword, SudoBinding: &binding}); err != nil {
		t.Fatal(err)
	}
	for _, probe := range []struct {
		name string
		host string
		port int
	}{{"another port", "ssh.example.test", 22}, {"another host", "other.example.test", 2222}, {"bad port", "ssh.example.test", 0}} {
		if _, _, ok := v.SudoPasswordForEndpoint(probe.host, probe.port); ok {
			t.Fatalf("%s offered a candidate", probe.name)
		}
	}
	var reads int
	provider.getHook = func() { reads++ }
	approval, got, ok := v.SudoPasswordForEndpoint("ssh.example.test", 2222)
	if !ok || got.Account != "deploy" || got.Host != "ssh.example.test" {
		t.Fatalf("endpoint lookup = %+v ok=%v", got, ok)
	}
	if reads != 0 {
		t.Fatalf("the catalogue lookup read provider material %d times", reads)
	}
	if _, err := v.GetSudoPassword(t.Context(), approval, got); err != nil || reads != 1 {
		t.Fatalf("approved material read: reads=%d err=%v", reads, err)
	}
	second := SudoBinding{Host: "ssh.example.test", Port: 2222, Account: "root"}
	if _, err := v.CreateNamed(t.Context(), credential.NewSecret("root fixture"),
		SecretMeta{Kind: KindSudoPassword, SudoBinding: &second}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := v.SudoPasswordForEndpoint("ssh.example.test", 2222); ok {
		t.Fatal("two accounts on one endpoint were offered as one candidate")
	}
}

// A plain login password is never a sudo candidate, whatever its endpoint.
func TestSudoPasswordForEndpointIgnoresTheLoginKind(t *testing.T) {
	v, _, _ := testVault(t, newTestProvider(ProviderSystem))
	mustSetup(t, v, "test-pass")
	if _, err := v.CreateNamed(t.Context(), credential.NewSecret("login fixture"), SecretMeta{Kind: KindPassword}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := v.SudoPasswordForEndpoint("ssh.example.test", 22); ok {
		t.Fatal("a login password was offered as a saved sudo password")
	}
}

// A second account on the endpoint must keep the offer ambiguous even while
// that account's row is being replaced. Counting only the READY rows made a
// rotation look like uniqueness and offered the surviving account to a
// challenge it may not answer.
func TestSudoPasswordForEndpointCountsARowMidRotation(t *testing.T) {
	v, _, _ := testVault(t, newTestProvider(ProviderSystem))
	mustSetup(t, v, "test-pass")
	deploy := SudoBinding{Host: "ssh.example.test", Port: 2222, Account: "deploy"}
	root := SudoBinding{Host: "ssh.example.test", Port: 2222, Account: "root"}
	for _, binding := range []SudoBinding{deploy, root} {
		if _, err := v.CreateNamed(t.Context(), credential.NewSecret("sudo "+binding.Account),
			SecretMeta{Kind: KindSudoPassword, SudoBinding: &binding}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, ok := v.SudoPasswordForEndpoint("ssh.example.test", 2222); ok {
		t.Fatal("two accounts were offered as one candidate")
	}
	// Mark the root row as being replaced, which is the state a rotation
	// leaves behind while the new material is written.
	v.mu.Lock()
	rootID := v.doc.Secrets[1].ID
	v.doc.Journal = append(v.doc.Journal, JournalEntry{Op: "replace", NewID: rootID})
	v.mu.Unlock()
	if _, _, ok := v.SudoPasswordForEndpoint("ssh.example.test", 2222); ok {
		t.Fatal("a row mid-rotation hid the second account and offered the first")
	}
}

// The single row an endpoint holds is offered only while it has a stable
// revision: a replacement in flight is nothing a card can confirm.
func TestSudoPasswordForEndpointWithholdsARowMidRotation(t *testing.T) {
	v, _, _ := testVault(t, newTestProvider(ProviderSystem))
	mustSetup(t, v, "test-pass")
	binding := SudoBinding{Host: "ssh.example.test", Port: 2222, Account: "deploy"}
	if _, err := v.CreateNamed(t.Context(), credential.NewSecret("sudo fixture"),
		SecretMeta{Kind: KindSudoPassword, SudoBinding: &binding}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := v.SudoPasswordForEndpoint("ssh.example.test", 2222); !ok {
		t.Fatal("the only row on the endpoint was not offered")
	}
	v.mu.Lock()
	id := v.doc.Secrets[0].ID
	v.doc.Journal = append(v.doc.Journal, JournalEntry{Op: "replace", NewID: id})
	v.mu.Unlock()
	if _, _, ok := v.SudoPasswordForEndpoint("ssh.example.test", 2222); ok {
		t.Fatal("a row mid-rotation was offered for confirmation")
	}
}

// A create that has not landed is a binding too: between the journal and the
// record, the endpoint already holds two accounts.
func TestSudoPasswordForEndpointCountsAJournaledCreate(t *testing.T) {
	v, _, _ := testVault(t, newTestProvider(ProviderSystem))
	mustSetup(t, v, "test-pass")
	deploy := SudoBinding{Host: "ssh.example.test", Port: 2222, Account: "deploy"}
	if _, err := v.CreateNamed(t.Context(), credential.NewSecret("sudo deploy"),
		SecretMeta{Kind: KindSudoPassword, SudoBinding: &deploy}); err != nil {
		t.Fatal(err)
	}
	root := deploy
	root.Account = "root"
	v.mu.Lock()
	v.doc.Journal = append(v.doc.Journal, JournalEntry{Op: "create", NewID: "credential:file:underway", SudoBinding: &root})
	v.mu.Unlock()
	if _, _, ok := v.SudoPasswordForEndpoint("ssh.example.test", 2222); ok {
		t.Fatal("a create in flight did not keep the offer ambiguous")
	}
}
