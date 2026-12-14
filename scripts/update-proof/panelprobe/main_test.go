package main

import (
	"strings"
	"testing"
)

func TestLocalMonitorEvidence(t *testing.T) {
	const first = `{"event":"sysmon:tick","value":{"serverID":"local","cpu":0,"memUsed":1,"memTotal":2,"uptime":1}}`
	const second = `{"event":"sysmon:tick","value":{"serverID":"local","cpu":30,"memUsed":2,"memTotal":3,"uptime":2}}`
	for _, check := range []struct {
		name, input, failure string
	}{
		{"two samples", first + "\n" + second, ""},
		{"one sample", first, "did not emit two local samples"},
		{"wrong host", strings.Replace(first, "local", "remote", 1), "different host"},
		{"unavailable", `{"event":"sysmon:status","value":{"serverID":"local","state":"unsupported","message":"collector unavailable"}}`, "collector unavailable"},
	} {
		t.Run(check.name, func(t *testing.T) {
			err := readMetrics(strings.NewReader(check.input), "local")
			if check.failure == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), check.failure) {
				t.Fatalf("got %v, want error containing %q", err, check.failure)
			}
		})
	}
}
