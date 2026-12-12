// The universal-slice check a darwin update makes before it swaps a bundle.
//
// The tag is not because debug/macho is darwin-only — it parses a Mach-O on any
// host, which is why the tests could run everywhere. It is because this check is
// reached from [darwinPlatform.VerifyExtracted] and nothing else: on a Linux
// analysis the dead-code ratchet reports a portable function whose only caller
// lives behind a darwin tag as unreachable from main(), and a baseline entry for
// it is not available (the baseline may only shrink). Moving the check onto
// darwinPlatform as a method would hide it behind RTA's interface blind spot
// instead — the gate would be quiet about a function that may genuinely be dead.
// Same tag as its caller, and the macOS CI job is where these tests run.

//go:build darwin

package update

import (
	"debug/macho"
	"errors"
	"fmt"
	"io/fs"
)

// verifyUniversalBinary checks that the Mach-O executable at path is a
// universal (fat) binary carrying both slices the darwin/universal release
// builds: arm64 and x86_64.
//
// The header is parsed with the standard library's debug/macho rather than by
// running /usr/bin/lipo. On macOS that path is a shim into Xcode's Command Line
// Tools: on a machine without them it is not installed at all, and on a machine
// that has them it refuses with "exit status 69" until somebody runs
// `sudo xcodebuild -license`. The release pipeline may depend on Xcode; the
// updater running on a user's Mac may not — an update that cannot be applied
// because a person never accepted a compiler toolchain's licence is a defect,
// and self-update is the one code path that has to work on a machine we know
// nothing about.
func verifyUniversalBinary(path string) error {
	fat, err := macho.OpenFat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// A bundle extracted without its executable is a different fault from
		// one carrying an executable that is not Mach-O, and the person fixing
		// it needs to know which.
		return fmt.Errorf("binary at %s is missing from the extracted bundle: %w", path, err)
	case errors.Is(err, macho.ErrNotFat):
		// Not a parse error but the very thing this refuses, so the message
		// names what the binary did carry.
		return fmt.Errorf("binary at %s is not universal: %s", path, nonUniversalReason(path))
	case err != nil:
		return fmt.Errorf("binary at %s is not a Mach-O executable: %w", path, err)
	}
	defer func() { _ = fat.Close() }()

	var (
		hasArm64 bool
		hasAmd64 bool
		found    []string
	)
	for _, arch := range fat.Arches {
		switch arch.Cpu {
		case macho.CpuArm64:
			hasArm64 = true
		case macho.CpuAmd64:
			hasAmd64 = true
		}
		found = append(found, sliceName(arch.Cpu))
	}
	if !hasArm64 || !hasAmd64 {
		return fmt.Errorf("universal binary at %s is missing slices: got %v, want both arm64 and x86_64", path, found)
	}
	return nil
}

// nonUniversalReason says why a binary [verifyUniversalBinary] refused is not
// universal: which single slice it carries, or that it is not Mach-O at all.
func nonUniversalReason(path string) string {
	thin, err := macho.Open(path)
	if err != nil {
		return "it is not a Mach-O executable"
	}
	defer func() { _ = thin.Close() }()
	return fmt.Sprintf("it carries only the %s slice", sliceName(thin.Cpu))
}

// sliceName spells a CPU type the way hours of searching for it would: "arm64",
// "x86_64", "ppc" — the words `lipo -archs` prints and Apple's documentation
// uses.
//
// It exists because debug/macho's own Cpu.String() does NOT do that. Go 1.27.4
// prints the constant's name: `CpuArm64`, `CpuPpc` (measured — a review round
// caught the previous version of these messages relying on it). A message whose
// whole job is to tell somebody which slice their bundle is missing must use the
// word they will find in `uname -m`, not the word Go's source uses.
//
// ONE OWNER for the spelling: both diagnostics above read it, so they cannot
// disagree about what to call the same architecture.
func sliceName(cpu macho.Cpu) string {
	switch cpu {
	case macho.CpuArm64:
		return "arm64"
	case macho.CpuAmd64:
		return "x86_64"
	case macho.Cpu386:
		return "i386"
	case macho.CpuArm:
		return "arm"
	case macho.CpuPpc:
		return "ppc"
	case macho.CpuPpc64:
		return "ppc64"
	}
	return fmt.Sprintf("cpu 0x%x", uint32(cpu))
}
