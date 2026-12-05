//go:build darwin

package endpoint_test

import (
	"testing"

	"github.com/shady2k/nocx/internal/helper/signing"
)

func TestHelperCarriesItsOwnLocalNetworkUsageDescription(t *testing.T) {
	bin, _ := helperBinary(t)
	if err := signing.CheckEmbeddedInfoPlist(bin, signing.HelperIdentifier); err != nil {
		t.Fatal(err)
	}
}
