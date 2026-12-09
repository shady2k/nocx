package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/version"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func manifestContract(t *testing.T) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	s, err := c.Compile("../../contracts/update/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func contractDocument() []byte {
	return []byte(fmt.Sprintf(`{"version":"0.8.0","released":"2026-10-29T00:00:00Z","notesUrl":"https://example.test/notes","build":{"commit":"%s","builtAt":"2026-10-28T10:00:00Z"},"artifacts":[{"os":"linux","arch":"amd64","format":"AppImage","url":"https://example.test/nocx.AppImage","sha256":"%s","size":123},{"os":"linux","arch":"arm64","format":"AppImage","url":"https://example.test/nocx-arm64.AppImage","sha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","size":123},{"os":"darwin","arch":"universal","format":"zip","url":"https://example.test/nocx.zip","sha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","size":123}],"helpers":[]}`, strings.Repeat("b", 40), strings.Repeat("c", 64)))
}

func validateManifestContract(t *testing.T, body []byte) {
	t.Helper()
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if err := manifestContract(t).Validate(doc); err != nil {
		t.Fatalf("manifest violates strict contract: %v\n%s", err, body)
	}
}

func TestUpdateManifest_DTOConformsToContract(t *testing.T) {
	for _, populated := range []bool{false, true} {
		t.Run(fmt.Sprintf("populated_helpers_%v", populated), func(t *testing.T) {
			var dto Manifest
			if err := json.Unmarshal(contractDocument(), &dto); err != nil {
				t.Fatal(err)
			}
			if populated {
				dto.Helpers = []HelperArtifact{{OS: "linux", Arch: "amd64", URL: "https://example.test/helper", SHA256: strings.Repeat("d", 64), Size: 456}}
			}
			body, err := json.Marshal(dto)
			if err != nil {
				t.Fatal(err)
			}
			validateManifestContract(t, body)
		})
	}
}

func TestUpdateManifest_OverTheWireConformsToContract(t *testing.T) {
	private := channelTestKey(t)
	srv := signedChannelRelay(t, contractDocument(), private)
	fetch := NewGitHubManifestFetcher(nil)
	fetch.BaseURL = srv.URL
	fetched, err := fetch.Fetch(context.Background())
	body, sig := fetched.Body, fetched.Signature
	if err != nil {
		t.Fatal(err)
	}
	// Validate both signed bytes off the socket and the verifier's real result;
	// accepting input while silently dropping build identity is not conformance.
	validateManifestContract(t, body)
	dto, err := VerifyManifest(body, string(sig), []ManifestKey{{Algorithm: Ed25519, Bytes: ed25519.PublicKey(private[ed25519.SeedSize:])}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	validateManifestContract(t, encoded)
}

func TestUpdateManifest_ContractRejectsDrift(t *testing.T) {
	s := manifestContract(t)
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing build", func(d map[string]any) { delete(d, "build") }},
		{"numeric helper protocol", func(d map[string]any) { d["helperProtocol"] = 42 }},
		{"empty helper protocol", func(d map[string]any) { d["helperProtocol"] = "" }},
		{"unknown top-level field", func(d map[string]any) { d["future"] = true }},
		{"missing commit", func(d map[string]any) { delete(contractBuild(t, d), "commit") }},
		{"missing build time", func(d map[string]any) { delete(contractBuild(t, d), "builtAt") }},
		{"extra build field", func(d map[string]any) { contractBuild(t, d)["future"] = true }},
		{"short commit", func(d map[string]any) { contractBuild(t, d)["commit"] = "abc1234" }},
		{"invalid timestamp", func(d map[string]any) { contractBuild(t, d)["builtAt"] = "2026-02-30T10:00:00Z" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(contractDocument(), &doc); err != nil {
				t.Fatal(err)
			}
			tc.mutate(doc)
			if err := s.Validate(doc); err == nil {
				t.Fatal("contract accepted invalid manifest")
			}
		})
	}
}

func contractBuild(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	build, ok := doc["build"].(map[string]any)
	if !ok {
		t.Fatal("fixture must contain an object build")
	}
	return build
}

func TestSignedManifestReportsHelperProtocolImpact(t *testing.T) {
	private := channelTestKey(t)
	keys := []ManifestKey{{Algorithm: Ed25519, Bytes: ed25519.PublicKey(private[ed25519.SeedSize:])}}
	var firstOffer string
	for _, tc := range []struct {
		protocol, impact string
	}{
		{"", "unknown"},
		{proto.Version, "matches"},
		{"9999", "changes"},
	} {
		t.Run(tc.impact, func(t *testing.T) {
			body := contractDocument()
			if tc.protocol != "" {
				body = bytes.Replace(body, []byte(`"version":`), fmt.Appendf(nil, `"helperProtocol":%q,"version":`, tc.protocol), 1)
			}
			validateManifestContract(t, body)
			srv := signedChannelRelay(t, body, private)
			fetch := NewGitHubManifestFetcher(nil)
			fetch.BaseURL = srv.URL
			ctx, logger := logtest.New(t)
			u := NewUpdater(UpdaterConfig{Platform: NewPlatform(), Fetcher: fetch, Keyring: keys, CurrentVersion: "0.7.0", Logger: logger})
			offer, err := u.Check(ctx)
			if err != nil || offer == nil || offer.HelperProtocolImpact != tc.impact {
				t.Fatalf("signed offer = %+v, error = %v, want impact %q", offer, err, tc.impact)
			}
			if offer.OfferID == "" || offer.OfferID == firstOffer {
				t.Fatalf("offer ID %q must change when the signed offer changes", offer.OfferID)
			}
			if firstOffer == "" {
				firstOffer = offer.OfferID
			}
		})
	}
}

func TestSignedOfferIDChangesWhenTheSameVersionNamesNewArtifactBytes(t *testing.T) {
	private := channelTestKey(t)
	keys := []ManifestKey{{Algorithm: Ed25519, Bytes: ed25519.PublicKey(private[ed25519.SeedSize:])}}
	initial := contractDocument()
	replacement := bytes.ReplaceAll(initial, []byte(strings.Repeat("c", 64)), []byte(strings.Repeat("d", 64)))
	check := func(body []byte) *UpdateInfo {
		srv := signedChannelRelay(t, body, private)
		fetch := NewGitHubManifestFetcher(nil)
		fetch.BaseURL = srv.URL
		ctx, logger := logtest.New(t)
		u := NewUpdater(UpdaterConfig{Platform: NewPlatform(), Fetcher: fetch, Keyring: keys, CurrentVersion: "0.7.0", Logger: logger})
		offer, err := u.Check(ctx)
		if err != nil || offer == nil {
			t.Fatalf("signed offer = %+v, error = %v", offer, err)
		}
		return offer
	}
	first, second := check(initial), check(replacement)
	if first.Version != second.Version || first.URL != second.URL || first.SHA256 == second.SHA256 || first.OfferID == second.OfferID {
		t.Fatalf("offers do not distinguish the replacement artifact: first=%+v second=%+v", first, second)
	}
}

func TestV081ManifestReaderAcceptsSignedHelperProtocol(t *testing.T) {
	// The manifest DTO and JSON decoding used by v0.8.1, before helperProtocol.
	type manifestV081 struct {
		Version   string                `json:"version"`
		Build     version.BuildIdentity `json:"build"`
		Helpers   []HelperArtifact      `json:"helpers"`
		Released  string                `json:"released"`
		NotesURL  string                `json:"notesUrl"`
		Artifacts []Artifact            `json:"artifacts"`
	}
	body := bytes.Replace(contractDocument(), []byte(`"version":`), []byte(`"helperProtocol":"42","version":`), 1)
	private := channelTestKey(t)
	encodedSignature := base64.StdEncoding.EncodeToString(ed25519.Sign(private, body))
	signature, err := base64.StdEncoding.DecodeString(encodedSignature)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(private[ed25519.SeedSize:]), body, signature) {
		t.Fatalf("v0.8.1 signature verification failed: %v", err)
	}
	var old manifestV081
	if err := json.Unmarshal(body, &old); err != nil {
		t.Fatal(err)
	}
	if old.Version != "0.8.0" || len(old.Artifacts) != 3 {
		t.Fatalf("v0.8.1 decoded %+v", old)
	}
}
