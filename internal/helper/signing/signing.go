// Package signing reads macOS codesign identity for the local helper.
// The release signs it with a stable identifier and certificate. Darwin's
// endpoint spawn gives it its own responsible code (ADR-qy0pf1va); orphaning
// alone does not do that, as the owner's procinfo evidence demonstrated.
package signing

import (
	"fmt"
	"strconv"
	"strings"
)

// The local helper is distinct responsible code, not the app's dev.nocx.
// Its identifier and certificate remain stable across builds.
const (
	HelperIdentifier = "dev.nocx.helper"
	Authority        = "nocx Project Code Signing"
)

// Report is the part of `codesign -d --verbose=4` this product decides on.
type Report struct {
	Identifier string
	Authority  []string
	Adhoc      bool
	// InfoPlist is how many entries the signature bound from the binary's
	// own __TEXT,__info_plist section: 0 means codesign printed
	// `Info.plist=not bound`, either because the section is absent (a build
	// without cmd/nocx-helper/identity_darwin.go, or one that crossed
	// architectures without it) or because what is on disk was never signed
	// over.
	InfoPlist int
}

// Parse reads the display output of `codesign -d --verbose=4`. It is
// deliberately line-based and forgiving about every key it does not use: the
// output has grown keys over macOS releases, and a parser that refused the
// unknown would make the gate fail on a macOS update instead of on the thing
// it guards.
func Parse(output string) Report {
	var report Report
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Identifier="):
			report.Identifier = strings.TrimPrefix(line, "Identifier=")
		case strings.HasPrefix(line, "Authority="):
			report.Authority = append(report.Authority, strings.TrimPrefix(line, "Authority="))
		case strings.HasPrefix(line, "Info.plist entries="):
			entries, err := strconv.Atoi(strings.TrimPrefix(line, "Info.plist entries="))
			if err == nil {
				report.InfoPlist = entries
			}
		case line == "Signature=adhoc":
			report.Adhoc = true
		}
	}
	return report
}

// Check refuses anything but the expected identity. Ad-hoc is named first and
// separately because it is the failure this gate was built for: an ad-hoc
// signature has no stable requirement at all, whatever its identifier says.
//
// THE BOUND INFO.PLIST IS PART OF THE IDENTITY, not decoration (ALX-2936). The
// helper's own NSLocalNetworkUsageDescription and identifier live in the bare
// Mach-O's __TEXT,__info_plist section, and a signature that does not bind
// that section is what `Info.plist=not bound` means: macOS then has a signed
// program with no usage description of its own, which is the state the audited
// helper on mac-mini was in (2026-12-05) beside a correctly bound one from the
// next nightly. It is checked here rather than in the workflow so the rule has
// one owner and one test.
func Check(report Report, identifier, authority string) error {
	if report.Adhoc {
		return fmt.Errorf("helper is ad-hoc signed (Signature=adhoc, Identifier=%s); "+
			"Local Network Privacy cannot track an ad-hoc program across builds", report.Identifier)
	}
	if report.Identifier != identifier {
		return fmt.Errorf("helper Identifier is %q, want %q", report.Identifier, identifier)
	}
	if report.InfoPlist == 0 {
		return fmt.Errorf("helper has no bound Info.plist (codesign reports Info.plist=not bound): " +
			"its own identifier and NSLocalNetworkUsageDescription are embedded in __TEXT,__info_plist, " +
			"and a signature that does not bind them leaves Local Network Privacy no description to record")
	}
	if len(report.Authority) == 0 {
		return fmt.Errorf("helper has no signing Authority; want %q", authority)
	}
	for _, got := range report.Authority {
		if got == authority {
			return nil
		}
	}
	return fmt.Errorf("helper is signed by %q, want an authority %q",
		strings.Join(report.Authority, ", "), authority)
}
