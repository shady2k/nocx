package sshtest

import "golang.org/x/crypto/ssh"

// KeyFingerprint identifies a public key offered to an SSH test fixture.
func KeyFingerprint(key ssh.PublicKey) string {
	return ssh.FingerprintSHA256(key)
}
