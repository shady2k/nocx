package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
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
		{"unchanged uptime", first + "\n" + strings.Replace(second, `"uptime":2`, `"uptime":1`, 1), "invalid CPU, memory or uptime"},
		{"negative CPU", first + "\n" + strings.Replace(second, `"cpu":30`, `"cpu":-1`, 1), "invalid CPU, memory or uptime"},
		{"CPU above 100", first + "\n" + strings.Replace(second, `"cpu":30`, `"cpu":101`, 1), "invalid CPU, memory or uptime"},
		{"zero used memory", first + "\n" + strings.Replace(second, `"memUsed":2`, `"memUsed":0`, 1), "invalid CPU, memory or uptime"},
		{"used memory above total", first + "\n" + strings.Replace(second, `"memUsed":2`, `"memUsed":4`, 1), "invalid CPU, memory or uptime"},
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

func TestPanelRequestReportsTransportErrorWithoutCapability(t *testing.T) {
	const capability = "private-panel-capability"
	root := &url.URL{Scheme: "http", Host: "127.0.0.1", Path: "/" + capability + "/"}
	cause := errors.New("connection refused")
	client := &http.Client{Transport: failingTransport{cause}}

	_, err := panelRequest(context.Background(), client, root, http.MethodGet, "api/panel", "")
	if err == nil || !strings.Contains(err.Error(), cause.Error()) || strings.Contains(err.Error(), capability) {
		t.Fatalf("want the transport cause without the capability URL, got %v", err)
	}
}

type failingTransport struct{ cause error }

func (transport failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, transport.cause
}
