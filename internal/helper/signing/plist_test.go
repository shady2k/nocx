package signing

import (
	"strings"
	"testing"
)

func TestEmbeddedPlistValues(t *testing.T) {
	const id = "<key>CFBundleIdentifier</key><string>dev.nocx.helper</string>"
	const usage = "<key>NSLocalNetworkUsageDescription</key><string>Connect to local servers.</string>"
	for _, tt := range []struct {
		name  string
		items string
		want  string
	}{
		{name: "expected values", items: id + usage},
		{name: "wrong bundle identifier", items: strings.Replace(id, "dev.nocx.helper", "dev.other", 1) + usage, want: "CFBundleIdentifier"},
		{name: "missing bundle identifier", items: usage, want: "CFBundleIdentifier"},
		{name: "missing purpose", items: id, want: "NSLocalNetworkUsageDescription"},
		{name: "blank purpose", items: id + "<key>NSLocalNetworkUsageDescription</key><string> \n </string>", want: "NSLocalNetworkUsageDescription"},
		{name: "wrong purpose type", items: id + "<key>NSLocalNetworkUsageDescription</key><true/>", want: "must be a string"},
		{name: "purpose inside another dictionary", items: id + "<key>Other</key><dict>" + usage + "</dict>", want: "NSLocalNetworkUsageDescription"},
		{name: "duplicate bundle identifier", items: id + id + usage, want: "duplicate"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := []byte("<plist version=\"1.0\"><dict>" + tt.items + "</dict></plist>\x00")
			err := checkPlist(data, HelperIdentifier)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}
