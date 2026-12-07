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
