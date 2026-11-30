package session

import "testing"

func TestPaneStackFencesIncarnationsAndClosesTopFirst(t *testing.T) {
	base := Ref{ID: "local", Identity: Identity{InstanceID: "backend", Epoch: 1}}
	remote := Ref{ID: "ssh", Identity: Identity{InstanceID: "backend", Epoch: 2}}
	old := remote
	old.Identity.Epoch--
	top := Ref{ID: "nested", Identity: Identity{InstanceID: "backend", Epoch: 3}}
	stack := NewPaneStack(base)

	if stack.Push(old, remote) || !stack.Push(base, remote) {
		t.Fatal("push must match the active incarnation")
	}
	if got, generation := stack.Active(); got != remote || generation != 1 {
		t.Fatalf("after push: %v at %d", got, generation)
	}
	if stack.Pop(old) {
		t.Fatal("an exit from another incarnation popped the active session")
	}
	if !stack.Pop(remote) {
		t.Fatal("the active exit did not restore the base")
	}
	if got, generation := stack.Active(); got != base || generation != 2 {
		t.Fatalf("after pop: %v at %d", got, generation)
	}
	if !stack.Push(base, remote) || !stack.Push(remote, top) {
		t.Fatal("could not build a three-session stack")
	}
	refs := stack.BeginClose()
	if len(refs) != 3 || refs[0] != top || refs[1] != remote || refs[2] != base {
		t.Fatalf("close order: %v", refs)
	}
	if stack.Pop(top) || stack.Push(base, remote) || len(stack.BeginClose()) != 0 {
		t.Fatal("closing did not fence further transitions")
	}
}
