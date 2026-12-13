//go:build darwin

package update

import (
	"context"
	"debug/macho"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// What VerifyExtracted runs on a Mac, asserted through VerifyExtracted itself
//
// The report behind this file (ALX-3815) was an update that failed on
// `lipo -archs … exit status 69 — You have not agreed to the Xcode license
// agreements`. The slice check no longer calls lipo, and universal_test.go
// proves the parsing — but it calls the helper, so it would keep passing if
// VerifyExtracted went back to shelling out to lipo tomorrow.
//
// The round-trip test cannot answer that either: CI never sets
// NOCX_INTEGRATION, so a test nobody runs reports nothing. (It no longer stops
// at the seal either — since this round it stubs the same two tools itself — but
// that only makes it a real test once somebody runs it.)
//
// So this file drives the real VerifyExtracted, with PATH pointing at a
// directory of its own: a codesign that accepts the seal, and a lipo that
// refuses with exactly the licence exit status. If VerifyExtracted executes
// anything besides codesign, the refusal it gets back is the failure. It needs
// no signed bundle and no Xcode, and it runs in the macOS CI job.
// ---------------------------------------------------------------------------

func TestVerifyExtracted_RunsNoToolBeyondCodesign(t *testing.T) {
	bundle := signedLookingBundle(t, fatBinary(t, uint32(macho.CpuArm64), uint32(macho.CpuAmd64)))

	bin := t.TempDir()
	writeStub(t, bin, "codesign", 0, "")
	// The refusal a Mac with an unaccepted Xcode licence answers with. Nothing
	// in the updater may run this any more; if something does, VerifyExtracted
	// returns its failure and this test is red.
	writeStub(t, bin, "lipo", 69,
		"You have not agreed to the Xcode license agreements. Please run 'sudo xcodebuild -license' from within a Terminal window to review and agree to the Xcode and Apple SDKs license.")
	t.Setenv("PATH", bin)

	if err := NewPlatform().VerifyExtracted(context.Background(), bundle); err != nil {
		t.Fatalf("VerifyExtracted ran a tool it no longer needs, or refused a universal bundle: %v", err)
	}
}

// TestVerifyExtracted_RefusesADamagedSeal is the control for the test above: it
// proves the stubbed PATH really is what VerifyExtracted runs, so a passing
// RunNoToolBeyondCodesign cannot be a stubbed harness that never reached the
// product.
func TestVerifyExtracted_RefusesADamagedSeal(t *testing.T) {
	bundle := signedLookingBundle(t, fatBinary(t, uint32(macho.CpuArm64), uint32(macho.CpuAmd64)))

	bin := t.TempDir()
	writeStub(t, bin, "codesign", 1, "code object is not signed at all")
	writeStub(t, bin, "lipo", 0, "x86_64 arm64")
	t.Setenv("PATH", bin)

	err := NewPlatform().VerifyExtracted(context.Background(), bundle)
	if err == nil {
		t.Fatal("a refused seal passed VerifyExtracted")
	}
	if !strings.Contains(err.Error(), "codesign verification") {
		t.Errorf("error %q does not name the seal check", err)
	}
}

// TestVerifyExtracted_RefusesAThinBinary holds the second half of the same
// promise through the same seam: the bundle is sealed, and the executable in it
// is the wrong shape.
func TestVerifyExtracted_RefusesAThinBinary(t *testing.T) {
	bundle := signedLookingBundle(t, thinBinary(uint32(macho.CpuArm64)))

	bin := t.TempDir()
	writeStub(t, bin, "codesign", 0, "")
	writeStub(t, bin, "lipo", 0, "x86_64 arm64")
	t.Setenv("PATH", bin)

	err := NewPlatform().VerifyExtracted(context.Background(), bundle)
	if err == nil {
		t.Fatal("a thin binary passed VerifyExtracted")
	}
	if !strings.Contains(err.Error(), "carries only the arm64 slice") {
		t.Errorf("error %q does not say which slice the binary has", err)
	}
}

// signedLookingBundle is a .app with the executable at the path the platform
// reads. "Signed-looking" is all it is: the seal is the stubbed codesign's
// verdict, which is the point — the slice check is what these tests are about.
func signedLookingBundle(t *testing.T, executable []byte) string {
	t.Helper()
	bundle := filepath.Join(t.TempDir(), "nocx.app")
	binary := filepath.Join(bundle, "Contents", "MacOS", "nocx")
	if err := os.MkdirAll(filepath.Dir(binary), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, executable, 0o755); err != nil { //nolint:gosec // test fixture stands in for the app's executable
		t.Fatal(err)
	}
	return bundle
}

// writeStub puts an executable script named name on PATH that exits with status
// and says output, standing in for a system tool.
func writeStub(t *testing.T, dir, name string, status int, output string) {
	t.Helper()
	body := "#!/bin/sh\n"
	if output != "" {
		body += "echo " + shellQuote(output) + "\n"
	}
	body += "exit " + strconv.Itoa(status) + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
}

// shellQuote single-quotes s for /bin/sh, so a message carrying an apostrophe
// ("'sudo xcodebuild -license'") reaches the stub's output unchanged.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
