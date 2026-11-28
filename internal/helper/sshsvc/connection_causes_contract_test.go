//go:build nocx_local_ssh

package sshsvc_test

import (
	"fmt"
	"testing"
)

func TestConnectionStateContractRejectsImpossibleCauses(t *testing.T) {
	schema := loadHelperSchema(t, "ssh.connection-state.schema.json")
	allowed := map[string]map[string]bool{
		"reconnecting": {"lost-link": true, "silence": true},
		"failed":       {"host-key-changed": true, "auth-rejected": true, "no-auth-method": true, "known-hosts-invalid": true},
		"ended":        {"lost-link": true, "released": true, "silence": true, "tainted": true},
	}
	for state, causes := range allowed {
		for _, cause := range []string{"host-key-changed", "auth-rejected", "no-auth-method", "known-hosts-invalid", "lost-link", "released", "silence", "tainted"} {
			t.Run(state+"/"+cause, func(t *testing.T) {
				attempt := ""
				if state == "reconnecting" {
					attempt = `,"attempt":1`
				}
				raw := []byte(fmt.Sprintf(`{"connectionId":"connection","seq":1,"generation":1,"state":%q,"stateMs":0,"cause":%q%s}`, state, cause, attempt))
				err := validateHelperJSON(schema, raw)
				if (err == nil) != causes[cause] {
					t.Fatalf("state %s cause %s: validation=%v, allowed=%v", state, cause, err, causes[cause])
				}
			})
		}
	}

	t.Run("knownHosts diagnostic allowed only on known-hosts-invalid", func(t *testing.T) {
		validParse := []byte(`{"connectionId":"connection","seq":1,"generation":1,"state":"failed","stateMs":0,"cause":"known-hosts-invalid","knownHosts":{"path":"/home/dev/.ssh/known_hosts","line":2}}`)
		if err := validateHelperJSON(schema, validParse); err != nil {
			t.Fatalf("valid knownHosts parse rejected: %v", err)
		}
		validRead := []byte(`{"connectionId":"connection","seq":1,"generation":1,"state":"failed","stateMs":0,"cause":"known-hosts-invalid","knownHosts":{"path":"/home/dev/.ssh/known_hosts"}}`)
		if err := validateHelperJSON(schema, validRead); err != nil {
			t.Fatalf("valid knownHosts unreadable rejected: %v", err)
		}
		wrongCause := []byte(`{"connectionId":"connection","seq":1,"generation":1,"state":"failed","stateMs":0,"cause":"auth-rejected","knownHosts":{"path":"/home/dev/.ssh/known_hosts","line":2}}`)
		if err := validateHelperJSON(schema, wrongCause); err == nil {
			t.Fatal("knownHosts on auth-rejected was admitted")
		}
	})
}
