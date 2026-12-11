package ssh

// THE ROUTE, AS THE DIAL SEES IT (ALX-3630 review).
//
// A connection behind a jump host is several handshakes in a row: every hop
// authenticates with its own credential, and each one can be the step that
// needs somebody at the screen, or the step a server refuses. A caller that
// asks either question of the DESTINATION alone — the arm its own profile
// names — is answering a question the dial does not answer, and the two
// disagree exactly where it costs the most: a destination whose credential is
// fully stored, reached through a bastion that ends by asking, whose keys the
// bastion refuses. The probe an open runs first dials that whole route
// (resolveRoute), so "can this open continue without a person" is a question
// about every step of it.
//
// This file is the one place that walk lives for such callers. It reads each
// hop through jumpConnectConfig — the same function resolveRoute dials with —
// so a caller cannot describe a route the dial would not take.

// RouteStep is one JUMP HOP of a connection's route: the address the profile
// names, and the credential facts that hop's own dial is decided from.
//
// The destination is not a RouteStep: it is the ConnectConfig itself, whose
// address and credential the caller already holds and whose words come from
// ConnectConfig.DialCredential. Jump is the hop's position instead, so what a
// sentence says about a hop ("the first jump host of this route") and what a
// refusal names are the same number.
type RouteStep struct {
	// Host is the hop's host as the connection names it, which is the address
	// the dial resolves — never a second reading of the flat JumpHost field.
	Host string
	// User and Port are what the hop's config names. Zero means "resolution
	// decides", exactly as it does at the dial.
	User string
	Port int
	// Credential is the arm this hop signs with, in the ladder's own facts.
	Credential DialCredential
	// Jump is the hop's position in dial order, 1-based: the first bastion
	// first, the destination last and not among them.
	Jump int
}

// JumpRouteSteps answers this connection's jump hops in dial order — the first
// bastion first — or nil for a direct connection.
//
// A chain whose parent names no host stops the walk the way resolveRoute
// refuses it: there is no step to describe, and describing one would invent an
// address nobody chose.
func (c *ConnectConfig) JumpRouteSteps() []RouteStep {
	if c == nil {
		return nil
	}
	var steps []RouteStep
	for parent, jump := c, 1; parent != nil && (parent.JumpHost != "" || parent.JumpConfig != nil); jump++ {
		hop := jumpConnectConfig(parent)
		if parent.JumpHost == "" || hop == nil {
			break
		}
		steps = append(steps, RouteStep{
			Host:       parent.JumpHost,
			User:       hop.User,
			Port:       hop.Port,
			Credential: hop.DialCredential(),
			Jump:       jump,
		})
		parent = hop
	}
	return steps
}

// NeedsPersonOnTheRoute reports whether ANY step of this connection's route —
// a jump hop or the destination — signs with a credential only a person can
// supply: a stored key or password none of it, the prompt rung, the server's
// own questions, or a discovery that ends by asking (DialCredential.NeedsPerson).
//
// It is the question a dial that has nobody to ask must answer before reading
// its own refusal as the last word: the selection probe an open runs first is
// such a dial, and a refusal it collects from a step that could have asked is
// not the pane's answer (ALX-3630). A route whose every step holds its
// credential answers false, and then the refusal IS the answer — one handshake
// for one person's one click (nocx-1ebrs.18).
func (c *ConnectConfig) NeedsPersonOnTheRoute() bool {
	if c == nil {
		return true
	}
	if c.DialCredential().NeedsPerson() {
		return true
	}
	for _, step := range c.JumpRouteSteps() {
		if step.Credential.NeedsPerson() {
			return true
		}
	}
	return false
}

// JumpStep answers the hop at position jump (1-based), or false when this
// connection's route has no such step.
func (c *ConnectConfig) JumpStep(jump int) (RouteStep, bool) {
	for _, step := range c.JumpRouteSteps() {
		if step.Jump == jump {
			return step, true
		}
	}
	return RouteStep{}, false
}
