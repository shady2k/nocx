//go:build nocx_crash_test && !release

package main

import (
	"os"
	"strings"
)

func maybeTriggerCrashTest() {
	switch os.Getenv("NOCX_HELPER_TEST_CRASH") {
	case "panic-first":
		panic("built-helper-first-panic")
	case "oversized":
		panic("built-helper-oversized-head\n" + strings.Repeat("middle-frame-line\n", 120000) + "\nbuilt-helper-oversized-tail")
	}
}
