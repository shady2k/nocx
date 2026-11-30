//go:build nocx_local_ssh

package app

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/helper/proto"
	gossh "golang.org/x/crypto/ssh"
)

// Refusing the install subsystem must not take down an already open shell on
// the same authenticated SSH connection. Exercise the real helper channel,
// not a fake whose Close cannot affect the transport.
func TestFarHelperInstallFailureKeepsSameConnectionShellWorking(t *testing.T) {
	for _, operation := range []string{"Find", "Install"} {
		t.Run(operation, func(t *testing.T) {
			srv := startPasswordSSHServer(t) // shell works, SFTP subsystem is refused
			secrets := &askRecorder{value: openPasswordFixturePassword}
			stand := startFilesStand(t, srv, secrets)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			shell := openPanes(t, ctx, openSeamOver(t, stand), paneConfig(srv, secrets, "pane-isolation"), "claim-isolation")
			output := make(chan string, 32)
			if err := shell.StartOutput(ctx, func(data []byte) error {
				select {
				case output <- string(data):
				case <-ctx.Done():
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			assertEcho := func(marker string) {
				t.Helper()
				if _, err := shell.Write([]byte(marker + "\n")); err != nil {
					t.Fatalf("write %s: %v", marker, err)
				}
				var got strings.Builder
				for !strings.Contains(got.String(), marker) {
					select {
					case data := <-output:
						got.WriteString(data)
					case <-shell.Done():
						t.Fatalf("shell ended waiting for %s", marker)
					case <-ctx.Done():
						t.Fatalf("shell did not echo %s: %v", marker, ctx.Err())
					}
				}
			}
			assertEcho("before-failure")
			if n := srv.connCount(); n != 1 {
				t.Fatalf("before failure: %d SSH connections, want 1", n)
			}
			host, portText, err := net.SplitHostPort(srv.addr)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(portText)
			if err != nil {
				t.Fatal(err)
			}
			target := farhelper.Target{HostKeyFingerprint: gossh.FingerprintSHA256(srv.hostSigner.PublicKey()), Destination: proto.SSHDestination{User: filesFixtureUser, Host: host, Port: port}}
			installer := &farHelperInstall{local: stand.opener, over: &sshOverHelper{local: stand.opener}}
			platform := farhelper.Platform{GOOS: "linux", GOARCH: "amd64"}
			if operation == "Find" {
				_, _, err = installer.Find(ctx, target, platform)
			} else {
				// Nil progress: this caller draws nothing, which
				// farhelper.Installer names as the ordinary case.
				_, err = installer.Install(ctx, target, platform, nil)
			}
			if err == nil {
				t.Fatalf("%s unexpectedly succeeded on host refusing SFTP", operation)
			}
			assertEcho("after-failure")
			if n := srv.connCount(); n != 1 {
				t.Fatalf("after failure: %d SSH connections, want same connection", n)
			}
		})
	}
}
