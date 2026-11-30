package session

// PaneStack tracks which session a pane presents. The registry still owns
// each session's lifetime. The caller serializes transitions with publishing
// the binding to the pane.
type PaneStack struct {
	active            Ref
	parked            []Ref
	bindingGeneration uint64
	closing           bool
}

func NewPaneStack(active Ref) PaneStack {
	return PaneStack{active: active}
}

func (p *PaneStack) Active() (Ref, uint64) {
	return p.active, p.bindingGeneration
}

// Push selects an opened session only if the caller still holds the active
// incarnation it intended to park.
func (p *PaneStack) Push(expectedActive, remote Ref) bool {
	if p.closing || p.active != expectedActive || remote.ID == "" || remote.ID == p.active.ID {
		return false
	}
	for _, ref := range p.parked {
		if ref.ID == remote.ID {
			return false
		}
	}
	p.parked = append(p.parked, p.active)
	p.active = remote
	p.bindingGeneration++
	return true
}

// Pop applies an authoritative exit of the active incarnation and restores
// the session just beneath it.
func (p *PaneStack) Pop(exited Ref) bool {
	if p.closing || p.active != exited || len(p.parked) == 0 {
		return false
	}
	last := len(p.parked) - 1
	p.active = p.parked[last]
	p.parked[last] = Ref{}
	p.parked = p.parked[:last]
	p.bindingGeneration++
	return true
}

// Replace selects a new incarnation of the foreground session while keeping
// the underlying sessions parked.
func (p *PaneStack) Replace(expectedActive, replacement Ref) bool {
	if p.closing || p.active != expectedActive || replacement.ID == "" {
		return false
	}
	for _, ref := range p.parked {
		if ref.ID == replacement.ID {
			return false
		}
	}
	p.active = replacement
	p.bindingGeneration++
	return true
}

// BeginClose prevents all further transitions and transfers the remaining
// session references to the closer, in teardown order.
func (p *PaneStack) BeginClose() []Ref {
	if p.closing {
		return nil
	}
	p.closing = true
	refs := make([]Ref, 0, len(p.parked)+1)
	refs = append(refs, p.active)
	for i := len(p.parked) - 1; i >= 0; i-- {
		refs = append(refs, p.parked[i])
	}
	p.active = Ref{}
	p.parked = nil
	return refs
}
