package signing

import (
	"bytes"
	"debug/macho"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

// CheckEmbeddedInfoPlist checks the actual usage description and bundle
// identifier in every Mach-O slice. The caller verifies the code signature
// separately, including its seal over the embedded plist.
func CheckEmbeddedInfoPlist(path, identifier string) error {
	fat, err := macho.OpenFat(path)
	if err == nil {
		defer func() { _ = fat.Close() }()
		for _, arch := range fat.Arches {
			if plistErr := checkMachOPlist(arch.File, identifier); plistErr != nil {
				return fmt.Errorf("Mach-O slice %s: %w", arch.Cpu, plistErr)
			}
		}
		return nil
	}
	if !errors.Is(err, macho.ErrNotFat) {
		return fmt.Errorf("read Mach-O: %w", err)
	}
	file, err := macho.Open(path)
	if err != nil {
		return fmt.Errorf("read thin Mach-O: %w", err)
	}
	defer func() { _ = file.Close() }()
	return checkMachOPlist(file, identifier)
}

func checkMachOPlist(file *macho.File, identifier string) error {
	for _, section := range file.Sections {
		if section.Seg != "__TEXT" || section.Name != "__info_plist" {
			continue
		}
		data, err := section.Data()
		if err != nil {
			return fmt.Errorf("read embedded Info.plist: %w", err)
		}
		return checkPlist(data, identifier)
	}
	return errors.New("missing __TEXT,__info_plist")
}

func checkPlist(data []byte, identifier string) error {
	type element struct {
		XMLName  xml.Name
		Text     string     `xml:",chardata"`
		Children []xml.Name `xml:",any"`
	}
	var plist struct {
		XMLName      xml.Name `xml:"plist"`
		Dictionaries []struct {
			Entries []element `xml:",any"`
		} `xml:"dict"`
	}
	// The helper embeds its XML as a C string with a trailing NUL.
	if err := xml.Unmarshal(bytes.TrimRight(data, "\x00"), &plist); err != nil {
		return fmt.Errorf("decode embedded Info.plist XML: %w", err)
	}
	if len(plist.Dictionaries) != 1 {
		return errors.New("embedded Info.plist must contain one dictionary")
	}
	entries := plist.Dictionaries[0].Entries
	if len(entries)%2 != 0 {
		return errors.New("embedded Info.plist has an unmatched key")
	}

	values := make(map[string]string, 2)
	for i := 0; i < len(entries); i += 2 {
		key, value := entries[i], entries[i+1]
		if key.XMLName.Local != "key" || len(key.Children) != 0 {
			return errors.New("embedded Info.plist has an invalid dictionary key")
		}
		switch key.Text {
		case "CFBundleIdentifier", "NSLocalNetworkUsageDescription":
			if _, exists := values[key.Text]; exists {
				return fmt.Errorf("duplicate embedded Info.plist key %s", key.Text)
			}
			if value.XMLName.Local != "string" || len(value.Children) != 0 {
				return fmt.Errorf("embedded Info.plist %s must be a string", key.Text)
			}
			values[key.Text] = value.Text
		}
	}
	if got := values["CFBundleIdentifier"]; got != identifier {
		return fmt.Errorf("embedded Info.plist CFBundleIdentifier = %q, want %q", got, identifier)
	}
	if strings.TrimSpace(values["NSLocalNetworkUsageDescription"]) == "" {
		return errors.New("embedded Info.plist NSLocalNetworkUsageDescription must be nonempty")
	}
	return nil
}
