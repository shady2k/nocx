//go:build nocx_local_ssh

package sshsvc

import (
	"context"
	"reflect"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	gossh "golang.org/x/crypto/ssh"
)

func TestClientConfigUsesCoordinatorHostKeyAlgorithms(t *testing.T) {
	for _, algorithms := range [][]string{nil, {gossh.KeyAlgoED25519, gossh.KeyAlgoECDSA256}} {
		ep := endpointOf(proto.SSHDestination{Identity: proto.SSHIdentity{Auth: proto.SSHAuthInteractive}, HostKeyAlgorithms: algorithms})
		cfg, err := (&Service{}).clientConfig(context.Background(), nil, ep, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg.HostKeyAlgorithms, algorithms) {
			t.Fatalf("algorithms = %v, want %v", cfg.HostKeyAlgorithms, algorithms)
		}
	}
}
