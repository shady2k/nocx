//go:build darwin

package update

import (
	"debug/macho"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// The universal slice check a darwin update makes before it swaps a bundle
//
// What a person does, and what happened: an in-app update on a Mac replaces a
// nightly with the next one; on a machine whose Xcode Command Line Tools are
// absent, or whose licence was never accepted, it failed at `stage: apply` with
// `lipo -archs ... exit status 69`. The check itself is unchanged — both slices
// must be in the binary — but it reads the Mach-O header in-process now, so the
// product needs no tool from Xcode to update itself.
//
// These tests carry the same build tag as the check they exercise: it is reached
// only from darwinPlatform.VerifyExtracted, and a portable function whose only
// caller is darwin code reads as unreachable on a Linux analysis. debug/macho
// itself is portable, so nothing here needs a Mac to parse — the tag follows the
// caller, and the macOS CI job is where they run.
// ---------------------------------------------------------------------------

func TestVerifyUniversalBinary_AcceptsBothSlices(t *testing.T) {
	path := writeBinary(t, "binary", fatBinary(t, uint32(macho.CpuArm64), uint32(macho.CpuAmd64)))

	if err := verifyUniversalBinary(path); err != nil {
		t.Fatalf("a fat binary carrying arm64 and x86_64 was refused: %v", err)
	}
}

// TestVerifyUniversalBinary_AcceptsReversedSliceOrder holds the property that
// this is a set membership test, not a position test: the release pipeline
// happens to emit x86_64 first, and the check must not depend on it.
func TestVerifyUniversalBinary_AcceptsReversedSliceOrder(t *testing.T) {
	path := writeBinary(t, "binary", fatBinary(t, uint32(macho.CpuAmd64), uint32(macho.CpuArm64)))

	if err := verifyUniversalBinary(path); err != nil {
		t.Fatalf("a fat binary carrying x86_64 and arm64 was refused: %v", err)
	}
}

// TestVerifyUniversalBinary_RefusesThinBinary is the case a person meets when
// the release pipeline stops producing a universal build: the bundle is valid
// and signed, and installing it would leave every other Mac unable to launch
// it. The message has to name the slice that is there, because "not universal"
// alone sends the reader looking for the wrong thing.
func TestVerifyUniversalBinary_RefusesThinBinary(t *testing.T) {
	// The file name is neutral on purpose: a name like "thin-arm64" would make
	// an assertion on the word "arm64" pass from the path alone, whatever the
	// message said. Every literal below has to come from the message.
	path := writeBinary(t, "binary", thinBinary(uint32(macho.CpuArm64)))

	err := verifyUniversalBinary(path)
	if err == nil {
		t.Fatal("a thin arm64 binary passed the universal check")
	}
	for _, want := range []string{"is not universal", "carries only the arm64 slice"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestVerifyUniversalBinary_RefusesFatMissingSlice covers the fat binary that
// is fat for the wrong two architectures — universal in shape, not in content.
func TestVerifyUniversalBinary_RefusesFatMissingSlice(t *testing.T) {
	path := writeBinary(t, "binary", fatBinary(t, uint32(macho.CpuArm64), uint32(macho.CpuPpc)))

	err := verifyUniversalBinary(path)
	if err == nil {
		t.Fatal("a fat arm64+ppc binary passed a check that wants arm64 and x86_64")
	}
	// The whole list, in order, from the message: an assertion on "arm64"
	// alone would pass on this fixture for the wrong reason.
	for _, want := range []string{"missing slices", "got [arm64 ppc]", "want both arm64 and x86_64"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestVerifyUniversalBinary_RefusesCorruptFile covers an extraction that
// damaged the executable: the bytes are not Mach-O at all.
func TestVerifyUniversalBinary_RefusesCorruptFile(t *testing.T) {
	path := writeBinary(t, "binary", []byte("this is not a Mach-O executable\n"))

	err := verifyUniversalBinary(path)
	if err == nil {
		t.Fatal("a file that is not Mach-O passed the universal check")
	}
	if !strings.Contains(err.Error(), "not a Mach-O executable") {
		t.Errorf("error %q does not say the file is not Mach-O", err)
	}
}

// TestVerifyUniversalBinary_RefusesMissingFile keeps the refusal a caller can
// act on: a bundle extracted without its executable is an error, not a panic.
func TestVerifyUniversalBinary_RefusesMissingFile(t *testing.T) {
	err := verifyUniversalBinary(filepath.Join(t.TempDir(), "binary"))
	if err == nil {
		t.Fatal("a missing binary passed the universal check")
	}
	// A bundle extracted without its executable is not a bundle carrying a
	// damaged one, and saying "not a Mach-O executable" about a file that is
	// not there sends the reader to the wrong place.
	if !strings.Contains(err.Error(), "is missing from the extracted bundle") {
		t.Errorf("error %q does not say the file is missing", err)
	}
	if strings.Contains(err.Error(), "not a Mach-O executable") {
		t.Errorf("error %q calls an absent file a malformed one", err)
	}
}

func writeBinary(t *testing.T, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fatBinary builds a structural fat Mach-O carrying the given CPU types, so the
// check can be exercised without a real 100 MB bundle. Each slice is a minimal
// 64-bit Mach-O header — enough for debug/macho to read a CPU type from, and
// deliberately not runnable.
func fatBinary(t *testing.T, cpus ...uint32) []byte {
	t.Helper()
	const (
		thinHeaderSize = 32   // minimal MH_MAGIC_64 header
		sliceStride    = 4096 // page-aligned, as lipo lays them out
		firstOffset    = 4096
		cpuSubtypeAll  = 0x00000003
		fatMagic       = 0xcafebabe
		machMagic64    = 0xfeedfacf
	)

	offsets := make([]int, len(cpus))
	size := firstOffset
	for i := range cpus {
		offsets[i] = firstOffset + i*sliceStride
		size = offsets[i] + thinHeaderSize
	}

	out := make([]byte, size)
	putBE := func(v uint32, at int) { binary.BigEndian.PutUint32(out[at:], v) }
	putLE := func(v uint32, at int) { binary.LittleEndian.PutUint32(out[at:], v) }

	putBE(fatMagic, 0)
	putBE(uint32(len(cpus)), 4) //nolint:gosec // a test fixture with a handful of slices
	for i, cpu := range cpus {
		at := 8 + i*20 // fat_header is 8 bytes; fat_arch is 5 uint32
		putBE(cpu, at)
		putBE(cpuSubtypeAll, at+4)
		putBE(uint32(offsets[i]), at+8) //nolint:gosec // small fixture offsets
		putBE(thinHeaderSize, at+12)
		putBE(12, at+16) // align = 2^12
	}
	for i, cpu := range cpus {
		at := offsets[i]
		putLE(machMagic64, at)
		putLE(cpu, at+4)
		putLE(cpuSubtypeAll, at+8)
	}
	return out
}

// thinBinary builds a single-architecture Mach-O header.
func thinBinary(cpu uint32) []byte {
	out := make([]byte, 32)
	binary.LittleEndian.PutUint32(out[0:], 0xfeedfacf) // MH_MAGIC_64
	binary.LittleEndian.PutUint32(out[4:], cpu)
	binary.LittleEndian.PutUint32(out[8:], 0x00000003)
	return out
}
