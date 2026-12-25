package completion

import (
	"context"
	"strings"
	"testing"
)

type guardConn struct{ stdout []byte }

func (c *guardConn) Complete(context.Context, CompletionProbe) (*ExecResult, error) {
	return &ExecResult{Stdout: c.stdout}, nil
}

func (c *guardConn) Close() error { return nil }

// TestSSHCompleter_FullSlotsCancelInsteadOfQueueing proves a third completion
// does not start a probe while two are already in flight: withdrawal is
// immediate and the provider is never asked for a lease.
func TestSSHCompleter_FullSlotsCancelInsteadOfQueueing(t *testing.T) {
	providerCalled := false
	c := NewSSH(func(context.Context, string) (ProbeConn, error) {
		providerCalled = true
		return &guardConn{}, nil
	})
	c.slots <- struct{}{}
	c.slots <- struct{}{}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resp, err := c.Complete(ctx, Request{Host: "host", Cwd: "/", Line: "ls", Pos: 2, Limit: 10})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if providerCalled {
		t.Fatal("provider was called despite the slots being full and the context cancelled")
	}
	if resp.Reason != "cancelled" {
		t.Fatalf("reason = %q, want cancelled", resp.Reason)
	}
	if len(resp.Candidates) != 0 {
		t.Fatalf("candidates = %+v, want none", resp.Candidates)
	}
}

// TestParseCompletionOutput_RejectsInvalidRows proves the wire parser never
// turns an empty name or an unknown source into a candidate.
func TestParseCompletionOutput_RejectsInvalidRows(t *testing.T) {
	nonce := "abcd1234"
	stdout := "NONCE:" + nonce + ":START\n" +
		"path\t\t/a/b\t0\n" +
		"bogus\tname\n" +
		"\tname\n" +
		"command\tgit\n" +
		"NONCE:" + nonce + ":END\n"
	resp := parseCompletionOutput([]byte(stdout), nonce, 20)
	if resp.Truncated {
		t.Fatal("valid frame marked truncated")
	}
	if len(resp.Candidates) != 1 {
		t.Fatalf("candidates = %+v, want only git", resp.Candidates)
	}
	if resp.Candidates[0].Name != "git" || resp.Candidates[0].Source != "command" {
		t.Fatalf("candidate = %+v, want git/command", resp.Candidates[0])
	}
	if strings.Contains(resp.Reason, "bogus") {
		t.Fatalf("unexpected reason %q", resp.Reason)
	}
}
