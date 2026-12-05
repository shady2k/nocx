// Command check-helper-signature refuses a Mach-O whose code identity is not
// the stable one this product ships (nocx-vh2hr.1.7).
//
// The release build signs the two darwin local helpers — and, since ALX-2936,
// the two darwin helpers it publishes for remote hosts — with the app's
// certificate and the fixed identifier dev.nocx.helper, then runs this command
// on each signed binary before it is repackaged. It exists as a command rather
// than a shell grep because the rule it enforces — identifier, a bound
// Info.plist with the expected identity and usage description, authority,
// and "never ad-hoc" — is tested in internal/helper/signing.
//
// macOS only in practice: codesign is the tool it reads. It builds on every
// platform, which is what lets the check itself be tested here.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/shady2k/nocx/internal/helper/signing"
)

func main() {
	identifier := flag.String("identifier", signing.HelperIdentifier,
		"the code identity the binary must carry")
	authority := flag.String("authority", signing.Authority,
		"the signing authority the binary must carry")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(),
			"usage: %s [-identifier id] [-authority name] <mach-o>\n", os.Args[0])
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	path := flag.Arg(0)
	report, err := checkSignature(path, *identifier, *authority)
	if err != nil {
		fail("%s: %v\n", path, err)
	}
	_, _ = fmt.Printf("%s: Identifier=%s Authority=%s Info.plist entries=%d\n",
		path, report.Identifier, strings.Join(report.Authority, ", "), report.InfoPlist)
}

func checkSignature(path, identifier, authority string) (signing.Report, error) {
	// The seal first: an identity printed for a broken signature proves
	// nothing about the bytes the helper will run.
	//nolint:gosec // the binary is the operator's argument; codesign is fixed argv
	if out, err := exec.Command("codesign", "--verify", "--strict", "--all-architectures", path).CombinedOutput(); err != nil {
		return signing.Report{}, fmt.Errorf("codesign does not verify: %w\n%s", err, out)
	}
	if err := signing.CheckEmbeddedInfoPlist(path, identifier); err != nil {
		return signing.Report{}, err
	}
	out, err := exec.Command("codesign", "-d", "--verbose=4", path).CombinedOutput() //nolint:gosec // fixed argv; the binary is the operator's argument
	if err != nil {
		return signing.Report{}, fmt.Errorf("codesign cannot read the signature: %w\n%s", err, out)
	}
	report := signing.Parse(string(out))
	if err := signing.Check(report, identifier, authority); err != nil {
		return signing.Report{}, err
	}
	return report, nil
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "check-helper-signature: "+format+"\n", args...)
	os.Exit(1)
}
