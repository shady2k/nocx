package capability_test

import (
	"context"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/vault"
)

const testSecretRow = "secrow:sealed"

func runConfigWrite(
	t *testing.T,
	profiles *fakeProfileRepo,
	groups *fakeGroupRepo,
	rows capability.RowResolver,
	fn func(context.Context, capability.ConfigService) error,
) error {
	t.Helper()
	cfgGate, vltGate, _, _, _, _ := testGates()
	op := capability.NewConfigOperation(
		storePlan(cfgGate, vltGate), profiles, groups, nil, newProfileService(t), nil, rows)
	return op.Run(context.Background(), fn)
}

func vaultWithSecretRow() *fakeVaultSeam {
	seam := newFakeVault()
	seam.rows[testSecretRow] = "sec:v1:file:fakea"
	return seam
}

// A sealed Vault still names its rows in the stored document, so resolving
// from document metadata would let a duplicated connection be saved bound to
// a secret the server cannot serve. The write must fail and leave the profile
// store untouched.
func TestSealedVaultRefusesProfileCreateWithSecretRow(t *testing.T) {
	profiles := &fakeProfileRepo{profiles: []profile.SSHProfile{{
		Base: profile.Base{ID: "ssh:custom:original", Name: "original"},
		Options: profile.StoredSSHProfileOptions{
			Host:           "example.com",
			PasswordSecret: "sec:v1:file:fakea",
		},
	}}}
	groups := &fakeGroupRepo{}
	seam := vaultWithSecretRow()
	seam.Seal()

	err := runConfigWrite(t, profiles, groups, seam, func(_ context.Context, svc capability.ConfigService) error {
		return svc.CreateProfile(profile.SSHProfile{
			Base: profile.Base{ID: "ssh:custom:copy", Name: "copy"},
			Options: profile.StoredSSHProfileOptions{
				Host:           "example.com",
				PasswordSecret: testSecretRow,
			},
		})
	})
	if !errors.Is(err, vault.ErrVaultSealed) {
		t.Fatalf("CreateProfile error = %v, want ErrVaultSealed", err)
	}
	if len(profiles.profiles) != 1 {
		t.Fatalf("profile store has %d profiles, want only the original", len(profiles.profiles))
	}
}

func TestSealedVaultRefusesProfileUpdateWithSecretRow(t *testing.T) {
	original := profile.SSHProfile{
		Base: profile.Base{ID: "ssh:custom:original", Name: "original"},
		Options: profile.StoredSSHProfileOptions{
			Host:           "example.com",
			PasswordSecret: "sec:v1:file:fakea",
		},
	}
	profiles := &fakeProfileRepo{profiles: []profile.SSHProfile{original}}
	groups := &fakeGroupRepo{}
	seam := vaultWithSecretRow()
	seam.Seal()

	err := runConfigWrite(t, profiles, groups, seam, func(_ context.Context, svc capability.ConfigService) error {
		updated := original
		updated.Name = "renamed"
		updated.Options.PasswordSecret = testSecretRow
		return svc.UpdateProfile(updated)
	})
	if !errors.Is(err, vault.ErrVaultSealed) {
		t.Fatalf("UpdateProfile error = %v, want ErrVaultSealed", err)
	}
	if len(profiles.profiles) != 1 {
		t.Fatalf("profile store has %d profiles, want 1", len(profiles.profiles))
	}
	if got := profiles.profiles[0]; got.Name != original.Name || got.Options.PasswordSecret != original.Options.PasswordSecret {
		t.Fatalf("stored profile changed after refused update: %+v", got)
	}
}

func TestSealedVaultRefusesProfilePatchWithSecretRow(t *testing.T) {
	original := profile.SSHProfile{
		Base:    profile.Base{ID: "ssh:custom:original", Name: "original"},
		Options: profile.StoredSSHProfileOptions{Host: "example.com"},
	}
	profiles := &fakeProfileRepo{profiles: []profile.SSHProfile{original}}
	groups := &fakeGroupRepo{}
	seam := vaultWithSecretRow()
	seam.Seal()

	err := runConfigWrite(t, profiles, groups, seam, func(_ context.Context, svc capability.ConfigService) error {
		return svc.PatchProfile(original.ID, map[string]any{
			"options.passwordSecret": testSecretRow,
		}, nil)
	})
	if !errors.Is(err, vault.ErrVaultSealed) {
		t.Fatalf("PatchProfile error = %v, want ErrVaultSealed", err)
	}
	if got := profiles.profiles[0].Options.PasswordSecret; got != "" {
		t.Fatalf("stored profile bound %q after refused patch", got)
	}
}

func TestUninitializedVaultRefusesProfileCreateWithSecretRow(t *testing.T) {
	profiles := &fakeProfileRepo{}
	groups := &fakeGroupRepo{}
	seam := vaultWithSecretRow()
	seam.state = vault.StateUninitialized

	err := runConfigWrite(t, profiles, groups, seam, func(_ context.Context, svc capability.ConfigService) error {
		return svc.CreateProfile(profile.SSHProfile{
			Base: profile.Base{ID: "ssh:custom:copy", Name: "copy"},
			Options: profile.StoredSSHProfileOptions{
				Host:           "example.com",
				PasswordSecret: testSecretRow,
			},
		})
	})
	if !errors.Is(err, vault.ErrVaultUninitialized) {
		t.Fatalf("CreateProfile error = %v, want ErrVaultUninitialized", err)
	}
	if len(profiles.profiles) != 0 {
		t.Fatalf("profile store has %d profiles, want 0", len(profiles.profiles))
	}
}

// A profile with no secret binding does not need the Vault to serve anything,
// so sealing the Vault must not refuse every config write.
func TestSealedVaultAcceptsProfileWriteWithoutSecretRow(t *testing.T) {
	profiles := &fakeProfileRepo{}
	groups := &fakeGroupRepo{}
	seam := vaultWithSecretRow()
	seam.Seal()

	err := runConfigWrite(t, profiles, groups, seam, func(_ context.Context, svc capability.ConfigService) error {
		return svc.CreateProfile(profile.SSHProfile{
			Base:    profile.Base{ID: "ssh:custom:plain", Name: "plain"},
			Options: profile.StoredSSHProfileOptions{Host: "example.com"},
		})
	})
	if err != nil {
		t.Fatalf("CreateProfile without a secret row failed while sealed: %v", err)
	}
	if len(profiles.profiles) != 1 {
		t.Fatalf("profile store has %d profiles, want 1", len(profiles.profiles))
	}
}

// The paired success: with the Vault open the same writes resolve the row to
// its stored reference and persist the profile.
func TestOpenVaultAcceptsProfileWritesWithSecretRow(t *testing.T) {
	profiles := &fakeProfileRepo{}
	groups := &fakeGroupRepo{}
	seam := vaultWithSecretRow()

	err := runConfigWrite(t, profiles, groups, seam, func(_ context.Context, svc capability.ConfigService) error {
		if err := svc.CreateProfile(profile.SSHProfile{
			Base: profile.Base{ID: "ssh:custom:copy", Name: "copy"},
			Options: profile.StoredSSHProfileOptions{
				Host:           "example.com",
				PasswordSecret: testSecretRow,
			},
		}); err != nil {
			return err
		}
		updated := profiles.profiles[0]
		updated.Name = "renamed"
		updated.Options.PasswordSecret = testSecretRow
		if err := svc.UpdateProfile(updated); err != nil {
			return err
		}
		return svc.PatchProfile(updated.ID, map[string]any{
			"options.passwordSecret": testSecretRow,
		}, nil)
	})
	if err != nil {
		t.Fatalf("open-vault profile writes failed: %v", err)
	}
	if len(profiles.profiles) != 1 {
		t.Fatalf("profile store has %d profiles, want 1", len(profiles.profiles))
	}
	if got := profiles.profiles[0].Options.PasswordSecret; got != "sec:v1:file:fakea" {
		t.Fatalf("stored %q, want the resolved reference", got)
	}
}

// Group defaults resolve rows through the same seam: a sealed Vault refuses
// the binding there too, and an open Vault stores the resolved reference.
func TestGroupDefaultsWithSecretRowFollowTheVaultState(t *testing.T) {
	newGroup := func() profile.ProfileGroup {
		row := testSecretRow
		return profile.ProfileGroup{
			ID:   "group:team",
			Name: "team",
			Defaults: &profile.ProfileDefaults{SparseSSHOptions: profile.SparseSSHOptions{
				PasswordSecret: &row,
			}},
		}
	}

	sealedProfiles := &fakeProfileRepo{}
	sealedGroups := &fakeGroupRepo{}
	sealedVault := vaultWithSecretRow()
	sealedVault.Seal()
	err := runConfigWrite(t, sealedProfiles, sealedGroups, sealedVault, func(_ context.Context, svc capability.ConfigService) error {
		return svc.CreateGroup(newGroup())
	})
	if !errors.Is(err, vault.ErrVaultSealed) {
		t.Fatalf("CreateGroup error = %v, want ErrVaultSealed", err)
	}
	if len(sealedGroups.groups) != 0 {
		t.Fatalf("group store has %d groups after refused write, want 0", len(sealedGroups.groups))
	}

	openProfiles := &fakeProfileRepo{}
	openGroups := &fakeGroupRepo{}
	openVault := vaultWithSecretRow()
	err = runConfigWrite(t, openProfiles, openGroups, openVault, func(_ context.Context, svc capability.ConfigService) error {
		return svc.CreateGroup(newGroup())
	})
	if err != nil {
		t.Fatalf("CreateGroup with open vault failed: %v", err)
	}
	if len(openGroups.groups) != 1 {
		t.Fatalf("group store has %d groups, want 1", len(openGroups.groups))
	}
	if got := openGroups.groups[0].Defaults.PasswordSecret; got == nil || *got != "sec:v1:file:fakea" {
		t.Fatalf("stored group default = %q, want the resolved reference", *got)
	}
}
