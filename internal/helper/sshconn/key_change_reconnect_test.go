//go:build nocx_local_ssh

package sshconn

// DETERMINISTIC INJECTED-CLOCK PROOF FOR Q8 + C3 (nocx-oalo1.7.4, ALX-2114).
//
// Proves directly on the real supervisor + carrier + in-process sshd +
// FaultProxy with an injected clock (zero sleeps):
//  1. A host key change during automatic reconnect fails during key exchange
//     BEFORE userauth, so the client signer's Sign / SignWithAlgorithm is
//     invoked ZERO times after the key change and the server sees ZERO userauth
//     callbacks.
//  2. The supervisor transitions to Failed(CauseHostKeyChanged) and advancing
//     the injected clock across multiple retry intervals (over 2 minutes)
//     triggers ZERO further dial attempts.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/sshtest"
	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

type countingSigner struct {
	inner gossh.Signer
	calls atomic.Int64
}

func (s *countingSigner) PublicKey() gossh.PublicKey { return s.inner.PublicKey() }

func (s *countingSigner) Sign(r io.Reader, data []byte) (*gossh.Signature, error) {
	s.calls.Add(1)
	return s.inner.Sign(r, data)
}

func (s *countingSigner) SignWithAlgorithm(r io.Reader, data []byte, algo string) (*gossh.Signature, error) {
	s.calls.Add(1)
	if as, ok := s.inner.(gossh.AlgorithmSigner); ok {
		return as.SignWithAlgorithm(r, data, algo)
	}
	return s.inner.Sign(r, data)
}

func newEd25519Signer(t *testing.T) gossh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	s, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	return s
}

func TestChangedHostKeyAtReconnectStopsAutoRetryWithZeroSignaturesOnInjectedClock(t *testing.T) {
	initialHostKey := newEd25519Signer(t)
	rotatedHostKey := newEd25519Signer(t)
	userSigner := &countingSigner{inner: newEd25519Signer(t)}

	var (
		hostMu        sync.RWMutex
		currentKey    = initialHostKey
		accepts       atomic.Int64
		kexFailed     atomic.Int64
		authCallbacks atomic.Int64
	)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			accepts.Add(1)
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				hostMu.RLock()
				hk := currentKey
				hostMu.RUnlock()
				cfg := &gossh.ServerConfig{
					PublicKeyCallback: func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
						authCallbacks.Add(1)
						if string(key.Marshal()) == string(userSigner.PublicKey().Marshal()) {
							return nil, nil
						}
						return nil, errors.New("unknown key")
					},
				}
				cfg.AddHostKey(hk)
				sc, chans, reqs, hsErr := gossh.NewServerConn(conn, cfg)
				if hsErr != nil {
					kexFailed.Add(1)
					return
				}
				defer func() { _ = sc.Close() }()
				go gossh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(gossh.UnknownChannelType, "test")
				}
			}(c)
		}
	}()

	proxy := sshtest.NewFaultProxy(t, ln.Addr().String())

	host, portStr, err := net.SplitHostPort(proxy.Addr())
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}

	t.Setenv("HOME", t.TempDir())
	clock := hostconntest.New()
	realClient, err := ssh.NewReal(log.NewSlogAdapter(nil))
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	t.Cleanup(func() { _ = realClient.Close() })
	carrier := NewWithOptions(realClient, log.NewSlogAdapter(nil), Options{
		Clock:   clock,
		Attempt: runAttempt,
	})

	expectedHostKey := initialHostKey.PublicKey().Marshal()
	spec := ssh.PooledSpec{
		Host:     host,
		Port:     port,
		User:     "dev",
		Identity: "key-1",
		Prepare: func(context.Context) (*gossh.ClientConfig, []ssh.PooledHop, error) {
			return &gossh.ClientConfig{
				User: "dev",
				Auth: []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
				HostKeyCallback: func(addr string, _ net.Addr, key gossh.PublicKey) error {
					if string(key.Marshal()) != string(expectedHostKey) {
						return &ssh.ErrHostKeyMismatch{
							Addr:        addr,
							KeyAlgo:     key.Type(),
							Fingerprint: gossh.FingerprintSHA256(key),
							Expected:    gossh.FingerprintSHA256(initialHostKey.PublicKey()),
							Key:         key.Marshal(),
						}
					}
					return nil
				},
				Timeout: 5 * time.Second,
			}, nil, nil
		},
	}

	// Retain two logical holders ("two tabs") under auto reconnect policy.
	rel1 := carrier.RetainConnection(spec.Key(), "auto")
	defer rel1()
	rel2 := carrier.RetainConnection(spec.Key(), "auto")
	defer rel2()

	lease, err := carrier.Acquire(context.Background(), spec)
	if err != nil {
		t.Fatalf("initial Acquire: %v", err)
	}
	defer lease.Release()

	if accepts.Load() != 1 || userSigner.calls.Load() == 0 {
		t.Fatalf("initial handshake counters unexpected: accepts=%d signCalls=%d", accepts.Load(), userSigner.calls.Load())
	}

	// Rotate the server host key, record baselines, then cut the transport.
	hostMu.Lock()
	currentKey = rotatedHostKey
	hostMu.Unlock()

	acceptsBefore := accepts.Load()
	kexFailedBefore := kexFailed.Load()
	signCallsBefore := userSigner.calls.Load()
	authCallbacksBefore := authCallbacks.Load()

	proxy.Cut()

	// Wait for the supervisor to notice the lost link and enter Reconnecting,
	// then advance the injected clock so the single automatic retry fires.
	sup := carrier.conns.Supervisor(spec.Key())
	waittest.WaitForTimeout(t, "supervisor enters Reconnecting after Cut", 10*time.Second, func() bool {
		return sup.Current().Kind == hostconn.Reconnecting
	})

	// Advance injected clock in steps until the single retry hits the rotated
	// host key and transitions the supervisor to terminal Failed(host-key-changed).
	waittest.WaitForTimeout(t, "supervisor transitions to Failed(host-key-changed)", 10*time.Second, func() bool {
		st := sup.Current()
		if st.Kind == hostconn.Failed && st.Cause == hostconn.CauseHostKeyChanged {
			return true
		}
		clock.Advance(2 * time.Second)
		return false
	})

	// Advance the injected clock across >2 minutes of retry windows to prove
	// auto-retry truly stopped with ZERO further handshakes.
	for i := 0; i < 15; i++ {
		clock.Advance(10 * time.Second)
	}

	if got := sup.Current(); got.Kind != hostconn.Failed || got.Cause != hostconn.CauseHostKeyChanged {
		t.Fatalf("final state = %+v, want Failed(host-key-changed)", got)
	}
	// The local server goroutine behind the FaultProxy sees the refused handshake
	// asynchronously: the client tears the connection down as soon as it rejects
	// the rotated host key, while gossh.NewServerConn on the server side only
	// returns — and bumps kexFailed — a moment later. Nothing above orders the
	// check against that goroutine, and the injected clock advances in
	// microseconds, so wait for the server to record the failure before asserting
	// the counters. The deltas stay strict: a wait that observes more than one
	// handshake still fails below, and a server that records none fails here.
	waittest.WaitForTimeout(t, "server records pre-userauth handshake failure", 5*time.Second, func() bool {
		return kexFailed.Load()-kexFailedBefore >= 1
	})

	if delta := accepts.Load() - acceptsBefore; delta != 1 {
		t.Fatalf("server accepted %d handshake(s) after key change across >2m of injected clock, want 1", delta)
	}
	if delta := kexFailed.Load() - kexFailedBefore; delta != 1 {
		t.Fatalf("server saw %d pre-userauth handshake failure(s), want 1", delta)
	}
	if delta := userSigner.calls.Load() - signCallsBefore; delta != 0 {
		t.Fatalf("client signer was called %d time(s) after host key change, want 0", delta)
	}
	if delta := authCallbacks.Load() - authCallbacksBefore; delta != 0 {
		t.Fatalf("server userauth callback fired %d time(s) after host key change, want 0", delta)
	}
}
