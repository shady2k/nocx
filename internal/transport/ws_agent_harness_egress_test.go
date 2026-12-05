package transport

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/vault"
	"github.com/shady2k/nocx/internal/vault/file"
	"github.com/shady2k/nocx/internal/vault/system"
)

func TestAgentHarnessEgressDeclineEndsRunDespiteAgentContinuing(t *testing.T) {
	policy := askObserveStore(t)
	path := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(path, []byte("api key: sk-proj-abcdefghijklmnopqrstuvwx"), 0o600); err != nil {
		t.Fatal(err)
	}
	permit := policy.Policy()
	permit.Observe.Decision = content.DecisionPermit
	permit.Observe.Scopes = nil
	script := approvalToolScript("files.read", map[string]any{"path": path})
	script.Steps[0].ContinueOnRPCError = true
	h := suspendedRunWith(t, egressPolicy{GlobalPolicy: policy, policy: permit}, script)
	h.deny(t, "once")
	raw := readNotification(t, h.conn, "agent.runState", 5*time.Second)
	var state agentRunState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state.State != string(content.RunFailed) {
		t.Fatalf("a declined result must end the run, even if the agent continues: %s", raw)
	}
	if state.Error != "the person declined to send the result to the model" {
		t.Fatalf("screen outcome lost: %s", raw)
	}
}

func TestAgentHarnessEgressScreeningFailureEndsRun(t *testing.T) {
	const withheld = "nocx could not check the tool result for secrets, so it was not sent to the agent."
	t.Run("unknown failure", func(t *testing.T) {
		h, state := askWithScreeningFailure(t, failingKnownMaterial{err: errors.New("screen unavailable")})
		if state.State != string(content.RunFailed) || state.Error != withheld {
			t.Fatalf("screen failure lost: %+v", state)
		}
		assertScreeningLog(t, h, "egress screening failed")
	})
	t.Run("missing vault value", func(t *testing.T) {
		ctx := t.Context()
		docs := storage.NewDocumentStore(t.TempDir())
		provider := file.New(docs, "vault-blob.json")
		reg, err := vault.NewRegistry(provider)
		if err != nil {
			t.Fatal(err)
		}
		v, err := vault.New(docs, reg, logtest.Slog(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(v.Close)
		if _, setupErr := v.Setup(ctx, vault.SetupRequest{Passphrase: "test"}); setupErr != nil {
			t.Fatal(setupErr)
		}
		const value = "missing-file-secret-fixture"
		id, err := v.CreateNamed(ctx, credential.NewSecret(value), vault.SecretMeta{Name: "file-entry", Kind: vault.KindPassword})
		if err != nil {
			t.Fatal(err)
		}
		// Delete through the provider so that the Vault catalogue still lists
		// the entry when Ask screens the result.
		if deleteErr := provider.Delete(ctx, id); deleteErr != nil {
			t.Fatal(deleteErr)
		}
		h, state := askWithScreeningFailure(t, adapterKnownMaterial(v))
		if state.State != string(content.RunFailed) || state.Error != withheld {
			t.Fatalf("screen failure lost: %+v", state)
		}
		assertScreeningLog(t, h, "vault-secret-not-found", string(id), value, vault.ErrSecretNotFound.Error())
	})
	t.Run("system keychain excluded", func(t *testing.T) {
		material := adapterKnownMaterial(vaultWithExcludedSystemRecord(t))
		matches, err := material.FindKnown(t.Context(), "ordinary command output")
		var providerErr *vault.ProviderError
		if matches != nil || !errors.Is(err, vault.ErrProviderUnavailable) ||
			!errors.As(err, &providerErr) || providerErr.Provider != vault.ProviderSystem || providerErr.Reason != vault.ReasonExcluded {
			t.Fatal("screening must fail closed with the excluded system provider reason")
		}

		h, state := askWithScreeningFailure(t, material)
		want := withheld + " This build cannot read a Vault entry stored in the system keychain. Check Settings → Vault."
		if state.State != string(content.RunFailed) || state.Error != want {
			t.Fatalf("screen failure lost: %+v", state)
		}
		assertScreeningLog(t, h, string(vault.ReasonExcluded))
	})
}

func askWithScreeningFailure(t *testing.T, material assistant.KnownMaterial) (*askHarness, agentRunState) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "output.txt")
	if err := os.WriteFile(path, []byte("ordinary command output"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := approvalToolScript("files.read", map[string]any{"path": path})
	script.Steps[0].ContinueOnRPCError = true
	h := newAskHarnessWithOpts(t, script,
		WithAgentPolicy(autonomousPolicyStore(t)), WithAgentKnownMaterial(material))
	sid := openLocalSession(t, h.conn)
	if _, rpcErr := askOverWire(t, h.conn, map[string]any{
		"askId": "failed-screen", "sessionId": sid, "question": "read the file", "cwd": dir,
	}, 1); rpcErr != nil {
		t.Fatalf("ask: %+v", rpcErr)
	}
	raw := readNotification(t, h.conn, "agent.runState", 10*time.Second)
	var state agentRunState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.script.ResultFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no successful tool result at the agent, stat error = %v", err)
	}
	return h, state
}

func assertScreeningLog(t *testing.T, h *askHarness, want string, private ...string) {
	t.Helper()
	for line := range strings.SplitSeq(h.logs.String(), "\n") {
		var entry struct {
			Message string `json:"msg"`
			Error   string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "agent ask: the run failed" {
			if entry.Error != want {
				t.Fatalf("Ask failure log should use the safe category %q", want)
			}
			for _, detail := range private {
				if strings.Contains(line, detail) {
					t.Fatal("Ask failure log contains a private screening detail")
				}
			}
			return
		}
	}
	t.Fatal("Ask failure was not logged")
}

func vaultWithExcludedSystemRecord(t *testing.T) *vault.Vault {
	t.Helper()
	docs := storage.NewDocumentStore(t.TempDir())
	openVault := func() *vault.Vault {
		reg, err := vault.NewRegistry(file.New(docs, "vault-blob.json"), system.NotInPlay())
		if err != nil {
			t.Fatal(err)
		}
		v, err := vault.New(docs, reg, logtest.Slog(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(v.Close)
		return v
	}
	v := openVault()
	if _, err := v.Setup(t.Context(), vault.SetupRequest{Passphrase: "test"}); err != nil {
		t.Fatal(err)
	}
	createSecret(t, v, "file-entry", "file-secret-fixture")
	v.Close()

	// Add the catalogue record left by a build that could use a system
	// keychain. Only the reference is persisted in this document.
	var doc vault.Document
	if found, err := docs.Read("vault.json", &doc); !found || err != nil {
		t.Fatalf("read Vault document: found %v, err %v", found, err)
	}
	doc.Secrets = append(doc.Secrets, vault.SecretRecord{
		ID: "sec:v1:system:00000000000000000000000000000001", Name: "legacy-system-entry", Kind: vault.KindPassword,
	})
	if err := docs.Write("vault.json", &doc); err != nil {
		t.Fatal(err)
	}

	v = openVault()
	if err := v.Unseal(t.Context(), vault.UnsealRequest{Passphrase: "test"}); err != nil {
		t.Fatal(err)
	}
	return v
}
