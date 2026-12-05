//go:build darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/helper/signing"
)

func TestValidSignatureDoesNotExcuseWrongEmbeddedPlist(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "main.c")
	if err := os.WriteFile(source, []byte("int main(void) { return 0; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const identifier = "<key>CFBundleIdentifier</key><string>dev.nocx.helper</string>"
	const usage = "<key>NSLocalNetworkUsageDescription</key><string>Connect to local servers.</string>"
	buildSlice := func(t *testing.T, arch, entries string) string {
		t.Helper()
		dir := t.TempDir()
		plist := filepath.Join(dir, "Info.plist")
		if err := os.WriteFile(plist, []byte("<plist version=\"1.0\"><dict>"+entries+"</dict></plist>"), 0o600); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(dir, "helper")
		runSigningFixture(t, "clang", "-arch", arch, "-o", bin, source, "-Wl,-sectcreate,__TEXT,__info_plist,"+plist)
		return bin
	}

	t.Run("thin with a different bundle identifier", func(t *testing.T) {
		bin := buildSlice(t, "arm64", strings.Replace(identifier, "dev.nocx.helper", "dev.other", 1)+usage)
		signFixture(t, bin)
		assertSignedFixtureRefused(t, bin, "CFBundleIdentifier")
	})
	t.Run("universal with a missing purpose in its non-native slice", func(t *testing.T) {
		native, other, cpu := "arm64", "x86_64", "CpuAmd64"
		if runtime.GOARCH == "amd64" {
			native, other, cpu = "x86_64", "arm64", "CpuArm64"
		}
		good := buildSlice(t, native, identifier+usage)
		bad := buildSlice(t, other, identifier)
		// Signing the whole universal file binds the native plist to both
		// code directories. Sign the slices separately so both seals verify
		// against their own plist after lipo combines them.
		signFixture(t, good)
		signFixture(t, bad)
		bin := filepath.Join(t.TempDir(), "universal-helper")
		runSigningFixture(t, "lipo", "-create", good, bad, "-output", bin)
		assertSignedFixtureRefused(t, bin, "Mach-O slice "+cpu+": embedded Info.plist NSLocalNetworkUsageDescription")
	})
	t.Run("a valid seal without the expected certificate", func(t *testing.T) {
		bin := buildSlice(t, "arm64", identifier+usage)
		signFixture(t, bin)
		runSigningFixture(t, "codesign", "--verify", "--strict", "--all-architectures", bin)
		_, err := checkSignature(bin, signing.HelperIdentifier, signing.Authority, strings.Repeat("A", 40))
		if err == nil || !strings.Contains(err.Error(), "codesign does not verify") {
			t.Fatalf("certificate pin should reject the seal: %v", err)
		}
	})
}

func signFixture(t *testing.T, bin string) {
	t.Helper()
	runSigningFixture(t, "codesign", "--force", "--sign", "-", "--identifier", signing.HelperIdentifier, bin)
}

func assertSignedFixtureRefused(t *testing.T, bin, want string) {
	t.Helper()
	// Ad-hoc signing still creates a verifiable seal. The plist refusal has
	// to come from the contents even though codesign accepts the seal.
	runSigningFixture(t, "codesign", "--verify", "--strict", "--all-architectures", bin)
	_, err := checkSignature(bin, signing.HelperIdentifier, signing.Authority, "")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("signature gate = %v, want %q", err, want)
	}
}

func runSigningFixture(t *testing.T, tool string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), tool, args...) // #nosec G204 -- fixture tools and arguments are selected by this test
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", tool, args, err, out)
	}
}
