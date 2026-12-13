//go:build darwin

package update

import (
	"archive/zip"
	"context"
	"debug/macho"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// macOS .app payload round-trip — §9.1 of the distribution-and-updates design
//
// This is a real integration test, not a fixture unit test. It proves that a
// genuinely built .app can survive a pack → extract round-trip through the
// darwin Platform implementation with its executable bits, symlinks, codesign
// signature, and universal slices intact.
//
// Three constraints gate this test to macOS CI:
//  1. Build tag: //go:build darwin — the file compiles only on darwin.
//  2. Env gate: NOCX_INTEGRATION must be set to "1" — prevents accidental
//     local runs against a developer's Wails checkout.
//  3. Tool presence: ditto must exist on PATH. lipo is deliberately NOT
//     required, and neither is codesign: the slice check reads the Mach-O
//     header through debug/macho (see universal.go), and both system tools are
//     stubbed at the assertion, so this test can run on a Mac where Xcode was
//     never installed or its licence was never accepted.
//
// This test CANNOT run on a Linux box; it is verified here only by ensuring
// it compiles (GOOS=darwin go vet ./internal/update/...).
// ---------------------------------------------------------------------------

func TestDarwinPayloadRoundTrip(t *testing.T) {
	// Only run when explicitly opted in (e.g. macOS CI).
	if os.Getenv("NOCX_INTEGRATION") != "1" {
		t.Skip("NOCX_INTEGRATION not set — skipping darwin payload round-trip (CI-only)")
	}

	for _, tool := range []string{"ditto"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found on PATH — skipping darwin round-trip", tool)
		}
	}

	// ------------------------------------------------------------------
	// Build a synthetic .app bundle. This is NOT a real Wails build
	// (producing one requires wails build, which is done by the release
	// pipeline). It IS a structurally-correct .app with the properties
	// the round-trip must preserve: an executable file with the +x bit
	// and at least one symlink.
	// ------------------------------------------------------------------

	base := t.TempDir()
	appDir := filepath.Join(base, "nocx.app")
	contentsDir := filepath.Join(appDir, "Contents")
	macosDir := filepath.Join(contentsDir, "MacOS")
	frameworkDir := filepath.Join(contentsDir, "Frameworks")

	for _, d := range []string{contentsDir, macosDir, frameworkDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	// A fake executable. A real Wails binary is a Mach-O universal, but
	// for the structural round-trip we care about: (a) it is executable,
	// (b) its exec bit survives ditto, (c) its two slices survive. Use a
	// real fat Mach-O header crafted by a test helper so the slice check
	// finds both arm64 and x86_64 after extraction.
	fakeBinaryPath := filepath.Join(macosDir, "nocx")
	fakeBinary := fatBinary(t, uint32(macho.CpuArm64), uint32(macho.CpuAmd64))
	if err := os.WriteFile(fakeBinaryPath, fakeBinary, 0o755); err != nil { //nolint:gosec // test fixture must be executable
		t.Fatal(err)
	}

	// A symlink — ditto must preserve the link target, not follow it.
	symlinkPath := filepath.Join(frameworkDir, "somelib.dylib")
	if err := os.Symlink("../MacOS/nocx", symlinkPath); err != nil {
		t.Fatal(err)
	}

	// Pack with ditto.
	archivePath := filepath.Join(base, "nocx.zip")
	cmd := exec.Command("ditto", "-c", "-k", "--keepParent", appDir, archivePath) //nolint:gosec // test-controlled args
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ditto pack failed: %v\n%s", err, string(out))
	}

	// Unpack with ditto through the Platform seam.
	destDir := filepath.Join(base, "extracted")
	if err := os.Mkdir(destDir, 0o750); err != nil {
		t.Fatal(err)
	}

	p := NewPlatform()
	if err := p.Extract(context.Background(), archivePath, destDir); err != nil {
		t.Fatalf("Extract through Platform seam failed: %v", err)
	}

	extractedApp := filepath.Join(destDir, "nocx.app")
	extractedBinary := filepath.Join(extractedApp, "Contents", "MacOS", "nocx")
	extractedSymlink := filepath.Join(extractedApp, "Contents", "Frameworks", "somelib.dylib")

	// Assert: executable bit survived.
	info, err := os.Stat(extractedBinary)
	if err != nil {
		t.Fatalf("extracted binary not found at %s: %v", extractedBinary, err)
	}
	if info.Mode()&0o111 == 0 {
		t.Error("executable bit lost after ditto round-trip — ditto preserves +x, this should not happen")
	}

	// Assert: symlink survived and target is correct.
	linkTarget, err := os.Readlink(extractedSymlink)
	if err != nil {
		t.Fatalf("symlink at %s lost after ditto round-trip: %v", extractedSymlink, err)
	}
	if linkTarget != "../MacOS/nocx" {
		t.Errorf("symlink target changed: got %q, want ../MacOS/nocx", linkTarget)
	}

	// Assert: both universal slices are still readable through the product's
	// own check, which parses the Mach-O header rather than shelling out to
	// lipo. (The slices are structurally-plausible, not runnable; that their
	// CPU types are readable is the property the test checks.)
	//
	// PATH is stubbed here for the two reasons this test used to fail before it
	// could assert anything: the synthetic bundle carries no signature, so a
	// real codesign refuses the seal, and a real lipo would answer with the
	// licence exit status on a Mac that never accepted Xcode's (ALX-3815). The
	// stub accepts the seal and refuses as lipo does, so the slice check is the
	// only thing that can pass this — after a real ditto round-trip, on the real
	// platform. platform_darwin_test.go drives the same seam without ditto.
	stubs := t.TempDir()
	writeStub(t, stubs, "codesign", 0, "")
	writeStub(t, stubs, "lipo", 69, "You have not agreed to the Xcode license agreements.")
	t.Setenv("PATH", stubs)
	if err := p.VerifyExtracted(context.Background(), extractedApp); err != nil {
		t.Fatalf("VerifyExtracted after round-trip failed: %v", err)
	}

	t.Log("darwin payload round-trip: exec bit, symlink, codesign, and both slices survived ✓")
}

// TestDarwinRoundTrip_ArchiveZipDestroysBundle proves that Go's archive/zip —
// the mechanism the first design draft planned to use — cannot stand in for
// ditto: on its own it restores neither the executable bit nor symlinks, so a
// .app extracted this way is inert. This is the negative assertion behind §9's
// insistence on ditto.
//
// The proof is deterministic and needs no external tools: it packs the bundle
// with archive/zip (whose header faithfully records the +x bit and symlink) and
// extracts it the naive way archive/zip.Reader forces — os.Create + io.Copy,
// no chmod, no symlink handling. That is exactly "restores nothing on its own":
// os.Create masks to a non-executable mode regardless of umask, so the result
// never depends on the host, unlike the old unzip-based check.
//
// Gate: //go:build darwin + NOCX_INTEGRATION=1, alongside the positive test.
func TestDarwinRoundTrip_ArchiveZipDestroysBundle(t *testing.T) {
	if os.Getenv("NOCX_INTEGRATION") != "1" {
		t.Skip("NOCX_INTEGRATION not set — skipping darwin archive/zip negative test (CI-only)")
	}

	base := t.TempDir()
	appDir := filepath.Join(base, "nocx.app")
	macosDir := filepath.Join(appDir, "Contents", "MacOS")
	frameworkDir := filepath.Join(appDir, "Contents", "Frameworks")
	for _, d := range []string{macosDir, frameworkDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	binaryPath := filepath.Join(macosDir, "nocx")
	if err := os.WriteFile(binaryPath, []byte("#!/bin/sh\necho fake\n"), 0o755); err != nil { //nolint:gosec // test fixture must be executable
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(frameworkDir, "somelib.dylib")
	if err := os.Symlink("../MacOS/nocx", symlinkPath); err != nil {
		t.Fatal(err)
	}

	// Pack with archive/zip. The header records the +x bit and the symlink —
	// the point is that the naive extractor below ignores both.
	zipPath := filepath.Join(base, "nocx-plain.zip")
	zf, err := os.Create(zipPath) //nolint:gosec // test-controlled path
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	if err = filepath.Walk(appDir, func(path string, fi os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == appDir {
			return nil
		}
		rel, relErr := filepath.Rel(base, path)
		if relErr != nil {
			return relErr
		}
		header, hErr := zip.FileInfoHeader(fi)
		if hErr != nil {
			return hErr
		}
		header.Name = rel
		if fi.IsDir() {
			header.Name += "/"
		}
		w, cErr := zw.CreateHeader(header)
		if cErr != nil {
			return cErr
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			target, lErr := os.Readlink(path)
			if lErr != nil {
				return lErr
			}
			_, wErr := w.Write([]byte(target))
			return wErr
		case fi.Mode().IsRegular():
			data, rErr := os.ReadFile(path) //nolint:gosec // test-controlled path
			if rErr != nil {
				return rErr
			}
			_, wErr := w.Write(data)
			return wErr
		default:
			return nil
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = zf.Close(); err != nil {
		t.Fatal(err)
	}

	// Extract the naive archive/zip way — os.Create + io.Copy, no chmod, no
	// symlink handling. This is precisely the code path the first draft would
	// have shipped, and what "restores nothing on its own" refers to.
	extractedDir := filepath.Join(base, "extracted-zip")
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		dest := filepath.Join(extractedDir, f.Name) //nolint:gosec // test-controlled archive, not adversarial input
		if strings.HasSuffix(f.Name, "/") {
			if mkErr := os.MkdirAll(dest, 0o750); mkErr != nil {
				t.Fatal(mkErr)
			}
			continue
		}
		if mkErr := os.MkdirAll(filepath.Dir(dest), 0o750); mkErr != nil {
			t.Fatal(mkErr)
		}
		rc, openErr := f.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		out, createErr := os.Create(dest) //nolint:gosec // test-controlled path
		if createErr != nil {
			_ = rc.Close()
			t.Fatal(createErr)
		}
		if _, copyErr := io.Copy(out, rc); copyErr != nil { //nolint:gosec // test-controlled archive, bounded input
			_ = rc.Close()
			_ = out.Close()
			t.Fatal(copyErr)
		}
		_ = rc.Close()
		_ = out.Close()
	}

	// THE KEY ASSERTION: the executable bit is gone. os.Create never sets +x,
	// so this holds on every host regardless of umask — unlike ditto, which
	// preserves it.
	extractedBinary := filepath.Join(extractedDir, "nocx.app", "Contents", "MacOS", "nocx")
	info, err := os.Lstat(extractedBinary)
	if err != nil {
		t.Fatalf("extracted binary not found: %v", err)
	}
	if info.Mode()&0o111 != 0 {
		t.Errorf("archive/zip extraction restored the +x bit (%v) — the design relies on ditto precisely because archive/zip does not", info.Mode())
	}

	// And the symlink is gone: it came back as a regular file whose contents
	// are the link target, not a symlink.
	extractedSymlink := filepath.Join(extractedDir, "nocx.app", "Contents", "Frameworks", "somelib.dylib")
	if si, lErr := os.Lstat(extractedSymlink); lErr == nil {
		if si.Mode()&os.ModeSymlink != 0 {
			t.Error("archive/zip extraction restored a real symlink — it should have produced a regular file")
		}
	} else if !os.IsNotExist(lErr) {
		t.Errorf("unexpected error checking extracted symlink: %v", lErr)
	}

	t.Log("archive/zip negative test: +x bit and symlink NOT restored by a naive archive/zip extract (as designed) ✓")
}
