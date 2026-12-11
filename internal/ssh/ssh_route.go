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
//
// # Which step is "first", measured rather than assumed
//
// resolveRoute builds the route from the destination outward, and the dial
// connects it in THAT order: dialRouteOnce and acquireHop recurse into
// route[:len-1] before dialing the endpoint they were asked for, so route[0] —
// the destination's own JumpHost — is the handshake this machine makes first,
// and the last element is reached through all the others. Measured on a
// two-bastion chain (ALX-3630 review, second round): the hop at index 0 refused
// first, and its host key was the first one checked.
//
// So the number a person reads is the slice index + 1, and RouteStep.Jump is
// that number — the same one ssh.ErrAuthFailed.Jump carries out of a failed
// handshake and PooledHop.Jump carries into one, so a sentence built from
// either names the same step. It is stamped by the DIAL (sshsvc's routeOf), not
// re-derived here, because two steps can share a host and an account.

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
	// Jump is the hop's position in DIAL order, 1-based: 1 is the hop this
	// machine connects to first (the destination's own JumpHost), and the last
	// element reached through all the others has the highest number. 0 is the
	// destination, which is not a RouteStep.
	Jump int
}

// JumpRouteSteps answers this connection's jump hops in dial order — the hop
// connected first first — or nil for a direct connection.
//
// The walk reads the chain from the destination outward, exactly as
// resolveRoute does, and that IS the dial order: each hop in the slice is
// reached through the next one (see the header). The number is stamped by the
// dial (PooledHop.Jump) and this walk answers the same one, so a sentence built
// here and a refusal reported by a handshake cannot disagree.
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
			// Position in this walk, replaced below by the dial's own.
			Jump: jump,
		})
		parent = hop
	}
	// The walk position IS the dial position (the header's measurement), so the
	// numbering is i+1 and nothing is reversed here. The check that keeps this
	// honest is sshsvc's: the number a refusal carries comes from the handshake,
	// not from this walk.
	for i := range steps {
		steps[i].Jump = i + 1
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

// JumpStep answers the hop at position jump (1-based, in dial order), or false
// when this connection's route has no such step.
func (c *ConnectConfig) JumpStep(jump int) (RouteStep, bool) {
	for _, step := range c.JumpRouteSteps() {
		if step.Jump == jump {
			return step, true
		}
	}
	return RouteStep{}, false
}
