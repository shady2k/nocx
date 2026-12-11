// The one resolver entry (design §5.7, C14, C17).
//
// Every way of opening an SSH connection asks the same question — "what does
// this destination mean, and can our transport serve it?" — and it is asked
// ONCE, here: a saved connection by id, an ad-hoc host as a quick connect
// names it, or a typed `ssh` line. The answer names the carrier: `ours`, the
// transport nocx dials itself, or `plain`, the system's ssh process, with a
// typed reason from a closed table.
//
// # Why the answer is not a hostconn.Plan
//
// hostconn.Plan carries a Key and a Material, and both are the CALLER's: the
// credential principal the key must include is established by the auth chain
// (a stored secret, a key's fingerprint, the prompt rung), and the material is
// a request only one carrier can read — a pooled spec for the x/crypto carrier,
// a command for the system-ssh one. A resolver that filled either would be
// guessing at the two facts it is not the owner of. So the answer states what
// resolution itself concludes — the carrier, the configuration our transport
// dials with, the reason it cannot, and the saved connection the destination
// resolved to — and the composition root renders that into the plan once it
// knows the principal.
//
// These are the words §5.7 uses for the two carriers. They are the RESOLVER's
// vocabulary, not a carrier's own name (Carrier.Name() answers the transport
// itself: "xcrypto", "plain").
package connection

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/plainssh"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/ssh"
)

// The carriers a resolution answers with (design §5.7).
const (
	// CarrierOurs is the transport nocx dials itself.
	CarrierOurs = "ours"
	// CarrierPlain is the system's ssh process, which nocx starts and then
	// only observes. The answer carries a Reason for it.
	CarrierPlain = "plain"
)

// PlainReason is the shared reason reported by the resolver and pane driver.
type PlainReason = hostconn.PlainReason

const (
	PlainReasonTypedOption     = hostconn.PlainReasonTypedOption
	PlainReasonProxyCommand    = hostconn.PlainReasonProxyCommand
	PlainReasonProxyJump       = hostconn.PlainReasonProxyJump
	PlainReasonCertificateFile = hostconn.PlainReasonCertificateFile
	PlainReasonPKCS11Provider  = hostconn.PlainReasonPKCS11Provider
	PlainReasonIdentityAgent   = hostconn.PlainReasonIdentityAgent
	PlainReasonSecurityKey     = hostconn.PlainReasonSecurityKey
	PlainReasonUserRequested   = hostconn.PlainReasonUserRequested
)

// ErrNoDestination is returned when a request names none, or more than one, of
// the three ways of naming one.
var ErrNoDestination = errors.New("a resolution names exactly one of a saved connection, a destination, or a typed line")

// Destination is an ad-hoc SSH destination as a quick connect, a saved session
// link or a typed line names it. User and Port are what the person stated;
// empty and zero mean "whatever the destination's own configuration says".
type Destination struct {
	Host string
	User string
	Port int
}

// TypedPlan is the renderer's reading of an interactive SSH line. Shell
// grammar is handled at the editor boundary; the resolver owns option policy.
type TypedPlan struct {
	Destination Destination
	Options     []string
}

const (
	PlainReasonNoSavedProfile    PlainReason = "no-saved-profile"
	PlainReasonAmbiguousProfiles PlainReason = "ambiguous-profiles"
	PlainReasonTypedConfig       PlainReason = "typed-config-unavailable"
)

// Request is one ask of the resolver. Exactly one field is set.
type Request struct {
	// ProfileID names a saved connection.
	ProfileID string
	// Destination is an ad-hoc host with no saved connection behind it.
	Destination *Destination
	// Typed is a rendered typed-ssh plan.
	Typed *TypedPlan
	// StoredRoute is used only when the named profile has been deleted.
	StoredRoute *StoredRoute
	// Restore keeps a stored destination independent of profiles created since it was opened.
	Restore bool
	// OpenPlain is the explicit action on a failed pane.
	OpenPlain bool
}

// StoredRoute is the pane's original destination and the host it reached.
type StoredRoute struct {
	Destination
	EffectiveHost string
}

// Answer is the resolver's verdict for one request.
type Answer struct {
	// Carrier is CarrierOurs or CarrierPlain.
	Carrier string
	// Host is the destination as the person named it — an alias stays an
	// alias, because that is the name the configuration's own settings are
	// keyed by (nocx-u0yy1). The dial resolves through it and never through
	// the canonical HostName the oracle answered.
	Host string
	// Config is the connection our transport dials with; set exactly when
	// Carrier is CarrierOurs.
	Config     *ssh.ConnectConfig
	HostConfig *ssh.HostConfig
	Plain      *proto.PlainSSHLaunch
	// Identities are the key files the configuration names for this
	// destination, in the order ssh would offer them. They are reported and
	// not copied into Config.KeyFile: the list is what ssh -G answers, and a
	// discovered default turned into a named credential would be offered
	// alone (the direct-host path's own rule).
	Identities []string
	// ProfileID is the saved connection explicitly chosen as the pane's
	// route. Config.ProfileID can separately identify a credential source.
	ProfileID string
	// Ambiguous names every saved connection that matched the destination
	// when more than one did. No credential is applied in that case, and the
	// answer says so instead of choosing (design §5.7).
	Ambiguous []string
	// Reason is why the system's ssh is the carrier; set exactly when
	// Carrier is CarrierPlain.
	Reason PlainReason
}

// ResolveConnection is the one entry (design §5.7). It asks `ssh -G` about
// the alias the user names. Matching can also ask about the alias without
// overrides, or about options for a ProxyJump hop. The resolved HostName
// never replaces the alias in those questions (nocx-u0yy1).
//
// An oracle that cannot answer degrades rather than refuses: the answer is
// built from what is known, with a warning, because a host has to open
// somehow. Only an oracle that answers lets the refusal table decide.
func (r *Resolver) ResolveConnection(ctx context.Context, req Request) (Answer, error) {
	attempt := *r
	attempt.open = &resolutionAttempt{
		ctx: ctx, forcePlain: req.OpenPlain, typed: req.Typed != nil, oracle: make(map[oracleQuery]oracleAnswer),
	}
	r = &attempt
	var answer Answer
	var err error
	switch {
	case req.ProfileID != "" && req.Destination == nil && req.Typed == nil:
		answer, err = r.resolveSaved(ctx, req.ProfileID)
		if errors.Is(err, ErrProfileNotFound) && req.StoredRoute != nil {
			answer, err = r.resolveStoredRoute(ctx, *req.StoredRoute)
		}
	case req.Typed != nil && req.ProfileID == "" && req.Destination == nil:
		answer, err = r.resolveTyped(ctx, *req.Typed)
	case req.Destination != nil && req.ProfileID == "" && req.Typed == nil:
		answer, err = r.resolveDestination(ctx, *req.Destination, !req.Restore && !req.OpenPlain)
	default:
		return Answer{}, ErrNoDestination
	}
	return answer, err
}

// resolveSaved answers a saved connection: its credential and its route,
// through the profile door's own resolution, with the refusal table asked of
// the same oracle answer.
func (r *Resolver) resolveSaved(ctx context.Context, profileID string) (Answer, error) {
	prof, err := r.findProfile(profileID)
	if err != nil {
		return Answer{}, err
	}
	eff, err := r.effective(prof)
	if err != nil {
		return Answer{}, err
	}
	dest := profileDestination(eff, prof.Options.Host)
	oracle, err := r.oracleConfig(ctx, dest, presentedIdentity(eff.ResolvedOptions))
	if err != nil {
		return Answer{}, err
	}
	answer, err := r.answerForSaved(&prof, oracle.config, dest, true, r.plainReason(oracle.config, eff.ResolvedOptions))
	if err == nil {
		answer.ProfileID = prof.ID
		if answer.Plain != nil {
			r.confirmPlainProfileAlias(&answer, prof.Name, oracle)
		}
	}
	return answer, err
}

// Some custom profiles keep a literal address and use the OpenSSH alias as
// their display name. Only use that name when the actual system SSH invocation
// confirms it selects the same endpoint and proxy route as the stored address.
func (r *Resolver) confirmPlainProfileAlias(answer *Answer, name string, original oracleAnswer) {
	if net.ParseIP(answer.Plain.Alias) == nil || name == answer.Plain.Alias || !original.proven() {
		return
	}
	oracle, ok := r.configResolver.(launchConfigResolver)
	if !ok {
		return
	}
	launch := *answer.Plain
	if len(launch.Jumps) != 0 {
		// The original lookup preceded the saved route's explicit -J.
		// Compare the two invocations with the same jump arguments.
		original = r.resolvePlainLaunchConfig(oracle, launch)
		if !original.proven() {
			return
		}
	}
	launch.Alias = name
	candidate := r.resolvePlainLaunchConfig(oracle, launch)
	if !candidate.proven() {
		return
	}
	hc := candidate.config
	if ssh.IdentityKey(hc) != ssh.IdentityKey(original.config) ||
		hc.ProxyJump != original.config.ProxyJump || hc.ProxyCommand != original.config.ProxyCommand {
		return
	}
	answer.Plain, answer.Host, answer.HostConfig = &launch, name, hc
}

func (r *Resolver) resolvePlainLaunchConfig(oracle launchConfigResolver, launch proto.PlainSSHLaunch) oracleAnswer {
	args, err := plainssh.LaunchArgs(launch)
	if err != nil {
		return oracleAnswer{}
	}
	hc, err := oracle.ResolveLaunchConfig(r.open.ctx, args, launch.Alias)
	return oracleAnswer{config: hc, exact: err == nil && hc != nil}
}

// resolveStoredRoute keeps the alias's OpenSSH directives when the stored
// account and port still resolve it to the host the pane reached.
func (r *Resolver) resolveStoredRoute(ctx context.Context, route StoredRoute) (Answer, error) {
	dest := route.Destination
	if route.EffectiveHost == "" {
		return r.resolveDestination(ctx, dest, false)
	}
	oracle, err := r.oracleConfig(ctx, dest, "")
	if err == nil && oracle.proven() && strings.EqualFold(oracle.config.HostName, route.EffectiveHost) {
		return r.answerForDestination(dest, oracle, false)
	}

	dest.Host = route.EffectiveHost
	oracle, err = r.oracleConfig(ctx, dest, "")
	if err != nil {
		return Answer{}, err
	}
	if !oracle.proven() || !strings.EqualFold(oracle.config.HostName, route.EffectiveHost) {
		return Answer{}, fmt.Errorf("OpenSSH could not confirm the stored host %q for the deleted profile", route.EffectiveHost)
	}
	return r.answerForDestination(dest, oracle, false)
}

// resolveDestination answers an ad-hoc host: the oracle's own reading of the
// alias, and the credential of a saved connection only when exactly one
// matches the destination by host, account and port (design §5.7).
func (r *Resolver) resolveDestination(ctx context.Context, dest Destination, matchProfiles bool) (Answer, error) {
	oracle, err := r.oracleConfig(ctx, dest, "")
	if err != nil {
		return Answer{}, err
	}
	return r.answerForDestination(dest, oracle, matchProfiles)
}

func (r *Resolver) answerForDestination(dest Destination, oracle oracleAnswer, matchProfiles bool) (Answer, error) {
	hc := oracle.config
	matchDest := dest
	if r.open.typed {
		// The oracle saw all user and port spellings, including -l and
		// -o User. Keep these effective values out of the launch arguments.
		matchDest.User, matchDest.Port = hc.User, hc.Port
	}
	resolved := effectiveDestination(matchDest, hc)
	var matched []string
	if matchProfiles {
		var matchErr error
		matched, matchErr = r.matchSaved(matchDest, oracle, false)
		if matchErr != nil {
			return Answer{}, matchErr
		}
	}
	reason := r.plainReason(hc, profile.SSHProfileOptions{})
	// The table is asked again WITH the matched connection's own credential,
	// because that credential decides whether an authentication directive is a
	// policy or a refusal: a stored Vault secret keeps the destination for our
	// transport, and a connection without one is refused exactly as it was.
	//
	// A TYPED line is not refined that way. The person's own command asked for
	// the directive it carries — `-o IdentityAgent=` on the line, or the
	// IdentityFile their configuration names — and a saved connection behind the
	// destination must not authenticate it some other way. The security-key row
	// stays refinable, because that one asks whether the file is OpenSSH's own
	// default and the profile's method is part of the answer.
	refinable := reason == "" || reason == PlainReasonSecurityKey ||
		(reason == PlainReasonIdentityAgent && !r.open.typed)
	if len(matched) == 1 && refinable {
		prof, err := r.findProfile(matched[0])
		if err != nil {
			return Answer{}, err
		}
		eff, err := r.effective(prof)
		if err != nil {
			return Answer{}, err
		}
		reason = r.plainReason(hc, eff.ResolvedOptions)
		// The saved connection supplies its credentials and the oracle
		// snapshot belongs to the name the person opened.
		return r.answerForSaved(&prof, hc, dest, false, reason)
	}
	if reason != "" {
		answer, err := r.plainAnswer(dest, hc, refusal{reason: reason}, nil)
		return answer.withAmbiguity(matched), err
	}
	if r.open.typed && matchProfiles {
		ref := refusal{reason: PlainReasonNoSavedProfile}
		if len(matched) > 1 {
			ref.reason = PlainReasonAmbiguousProfiles
		}
		// A jump that cannot use our saved route remains the more specific
		// explanation, even when there is no saved destination.
		if route, err := r.routeJumpFor(hc); err != nil {
			return Answer{}, err
		} else if route.refusal.reason != "" {
			ref = route.refusal
		}
		answer, err := r.plainAnswer(dest, hc, ref, nil)
		return answer.withAmbiguity(matched), err
	}
	answer, err := r.answerForAdHoc(hc, dest, resolved)
	return answer.withAmbiguity(matched), err
}

// resolveTyped uses the oracle answer for the exact typed argv. An explicit
// identity takes precedence over a saved credential.
func (r *Resolver) resolveTyped(ctx context.Context, plan TypedPlan) (Answer, error) {
	dest := plan.Destination
	if err := validateDestination(dest.Host); err != nil {
		return Answer{}, err
	}
	argv, identity, explicitJump, supported := typedOracleArgs(plan)
	if !supported {
		return r.plainAnswer(dest, &ssh.HostConfig{}, refusal{reason: PlainReasonTypedOption}, nil)
	}
	oracle, err := r.oracleArgv(ctx, argv)
	if err != nil {
		if ctx.Err() != nil {
			return Answer{}, ctx.Err()
		}
		return r.plainAnswer(dest, oracle.config, refusal{reason: PlainReasonTypedConfig}, nil)
	}
	r.open.explicitJump = explicitJump
	answer, err := r.answerForDestination(dest, oracle, identity == "")
	if err != nil || identity == "" {
		return answer, err
	}
	if answer.Plain != nil {
		answer.Plain.IdentityFile = identity
	} else {
		answer.Config.KeyFile = identity
	}
	return answer, nil
}

// typedOracleArgs admits only options we can honour or explain from the
// oracle's snapshot. In particular the wire cannot name another config file.
// A value stays in its own argument and can never become an option to ssh.
func typedOracleArgs(plan TypedPlan) (argv []string, identity string, explicitJump, supported bool) {
	argv = []string{"ssh", "-G"}
	for _, option := range plan.Options {
		if len(option) < 2 || option[0] != '-' {
			return nil, "", false, false
		}
		flag, value := option[:2], option[2:]
		switch flag {
		case "-t":
			if value != "" {
				return nil, "", false, false
			}
			argv = append(argv, flag)
			continue
		case "-i":
			if identity != "" {
				return nil, "", false, false
			}
			identity = value
		case "-J":
			explicitJump = true
		case "-l", "-p":
		case "-o":
			directive := strings.TrimSpace(value)
			separator := strings.IndexAny(directive, "= \t")
			if separator < 0 {
				return nil, "", false, false
			}
			optionValue := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(directive[separator:]), "="))
			if optionValue == "" {
				return nil, "", false, false
			}
			switch strings.ToLower(directive[:separator]) {
			case "identityfile":
				if identity != "" {
					return nil, "", false, false
				}
				identity = optionValue
			case "proxyjump":
				explicitJump = true
			case "user", "port", "proxycommand", "certificatefile", "pkcs11provider", "identityagent":
			default:
				return nil, "", false, false
			}
		default:
			return nil, "", false, false
		}
		if value == "" {
			return nil, "", false, false
		}
		argv = append(argv, flag, value)
	}
	if identity != "" && !path.IsAbs(identity) && !strings.HasPrefix(identity, "~/") {
		return nil, "", false, false
	}
	dest := plan.Destination
	if dest.Port != 0 {
		argv = append(argv, "-p", strconv.Itoa(dest.Port))
	}
	host := dest.Host
	if dest.User != "" {
		host = dest.User + "@" + host
	}
	return append(argv, "--", host), identity, explicitJump, true
}

// effectiveDestination fills the endpoint fields the caller left to OpenSSH.
func effectiveDestination(dest Destination, hc *ssh.HostConfig) Destination {
	if dest.User == "" {
		dest.User = hc.User
	}
	if dest.Port == 0 {
		dest.Port = hc.Port
		if dest.Port == 0 {
			dest.Port = defaultSSHPort
		}
	}
	return dest
}

func profileDestination(eff profile.EffectiveProfile, host string) Destination {
	dest := Destination{Host: host}
	if eff.Source["user"] != profile.FieldSourceDefault {
		dest.User = eff.ResolvedOptions.User
	}
	if eff.Source["port"] != profile.FieldSourceDefault {
		dest.Port = eff.ResolvedOptions.Port
	}
	return dest
}

// answerForSaved applies the saved credential to the destination's oracle answer.
func (r *Resolver) answerForSaved(prof *profile.SSHProfile, hc *ssh.HostConfig, dest Destination, ownsRoute bool, reason PlainReason) (Answer, error) {
	if reason != "" {
		if !ownsRoute {
			prof = nil
		}
		return r.plainAnswer(dest, hc, refusal{reason: reason}, prof)
	}
	resolveJump := r.routeJumpFor
	if ownsRoute || r.open.typed {
		resolveJump = func(hc *ssh.HostConfig) (jumpRoute, error) { return r.routeJump(prof, hc) }
	}
	route, err := resolveJump(hc)
	if err != nil {
		return Answer{}, err
	}
	if route.refusal.reason != "" {
		// A route refusal that belongs to a HOP keeps the saved credentials in
		// the answer: this open is still the saved connection's, and when its
		// secret lives in the Vault the sentence must say that the system's ssh
		// cannot carry it. A refusal of the DESTINATION's own drops them — the
		// system's ssh runs the name the person opened, with its own identity.
		if !ownsRoute && route.refusal.hop == "" {
			prof = nil
		}
		return r.plainAnswer(dest, hc, route.refusal, prof)
	}

	cfg, err := r.buildConfigForHost(prof, map[string]bool{prof.ID: true}, hc, &route.profileID)
	if err != nil {
		return Answer{}, err
	}
	return Answer{
		Carrier:    CarrierOurs,
		Host:       dest.Host,
		Config:     cfg,
		HostConfig: hc,
		Identities: hc.IdentityFiles,
	}, nil
}

// answerForAdHoc is the answer for a destination no saved connection takes:
// the oracle's own endpoint, and a configuration with no credential — the
// system's keys, the agent, and the prompt rung are what authenticate it.
func (r *Resolver) answerForAdHoc(hc *ssh.HostConfig, dest, resolved Destination) (Answer, error) {
	route, err := r.routeJumpFor(hc)
	if err != nil {
		return Answer{}, err
	}
	if route.refusal.reason != "" {
		return r.plainAnswer(dest, hc, route.refusal, nil)
	}
	cfg := &ssh.ConnectConfig{
		User: resolved.User,
		Port: resolved.Port,
	}
	cfg.AuthorizedEndpoint = net.JoinHostPort(hc.HostName, strconv.Itoa(resolved.Port))
	if route.profileID != "" {
		if err := r.attachJumpRoute(cfg, route.profileID, map[string]bool{}, ""); err != nil {
			return Answer{}, err
		}
	}
	return Answer{
		Carrier:    CarrierOurs,
		Host:       resolved.Host,
		Config:     cfg,
		HostConfig: hc,
		Identities: hc.IdentityFiles,
	}, nil
}

// jumpRoute is what a destination's route resolved to: either the saved
// connection the chain names, or the refusal that makes the chain the system's
// ssh to run.
type jumpRoute struct {
	profileID string
	refusal   refusal
}

// refusal is a carrier decision: the row of the table that decided it, and —
// when the row belongs to a saved JUMP rather than to the destination — that
// hop's own OpenSSH answer and name. The sentence a person reads has to name
// the directive of the configuration that set it (`ProxyCommand` on a jump is
// not the destination's), and naming it from the wrong answer would name a
// directive this host never carries.
type refusal struct {
	reason PlainReason
	// config is the answer the row was read from; nil means the
	// destination's own answer, which the caller already has.
	config *ssh.HostConfig
	// hop is the saved jump connection the row belongs to, empty when the row
	// is the destination's.
	hop string
}

// configOr is the answer this row was read from, falling back to the
// destination's own when the refusal is not a hop's.
func (ref refusal) configOr(fallback *ssh.HostConfig) *ssh.HostConfig {
	if ref.config != nil {
		return ref.config
	}
	return fallback
}

// routeJump decides a saved connection's route. A profile that names its own
// jump host owns its route, and the configuration's ProxyJump is not asked
// about it; a profile that names none takes the configuration's ProxyJump when
// it resolves to a saved connection.
func (r *Resolver) routeJump(prof *profile.SSHProfile, hc *ssh.HostConfig) (jumpRoute, error) {
	if r.open.explicitJump {
		return r.routeJumpFor(hc)
	}
	eff, err := r.effective(*prof)
	if err != nil {
		return jumpRoute{}, err
	}
	if eff.ResolvedOptions.JumpHost != "" {
		return r.savedRoute(eff.ResolvedOptions.JumpHost)
	}
	return r.routeJumpFor(hc)
}

// savedRoute answers whether a saved hop — and every hop behind it — is ours
// to dial, BEFORE the route is built. One open has one carrier: our dial cannot
// hand a hop to the system's ssh and keep the rest, so a single hop the
// refusal table sends to the system's ssh makes the whole route the system's
// ssh, with that hop's own answer as the reason.
func (r *Resolver) savedRoute(profileID string) (jumpRoute, error) {
	ref, err := r.savedRouteRefusal(profileID)
	if err != nil {
		return jumpRoute{}, err
	}
	return jumpRoute{profileID: profileID, refusal: ref}, nil
}

// savedRouteRefusal asks the refusal table of each saved hop in the order the
// dial opens them, with THAT hop's effective options and its own OpenSSH
// answer. It opens nothing: an agent is reached by a dial, and this question is
// asked before there is one.
//
// A hop's own credential is what decides whether an authentication directive is
// a policy or a refusal, exactly as it does for a saved connection opened
// directly — a jump whose profile binds its key in the Vault keeps the agent
// row off, and a jump set to the AGENT method keeps it on. A cycle is left to
// the route builder, which reports it with the chain it walked.
func (r *Resolver) savedRouteRefusal(profileID string) (refusal, error) {
	visited := map[string]bool{}
	for profileID != "" {
		if visited[profileID] {
			return refusal{}, nil
		}
		visited[profileID] = true
		prof, err := r.findProfile(profileID)
		if err != nil {
			return refusal{}, fmt.Errorf("jump host %s: %w", profileID, err)
		}
		eff, err := r.effective(prof)
		if err != nil {
			return refusal{}, fmt.Errorf("jump host %s: %w", profileID, err)
		}
		opts := eff.ResolvedOptions
		oracle, err := r.oracleConfig(r.open.ctx, profileDestination(eff, prof.Options.Host), presentedIdentity(opts))
		if err != nil {
			return refusal{}, err
		}
		if reason := r.plainReason(oracle.config, opts); reason != "" {
			return refusal{reason: reason, config: oracle.config, hop: savedHopName(prof)}, nil
		}
		profileID = opts.JumpHost
	}
	return refusal{}, nil
}

// savedHopName is how a jump connection is named in a sentence: the name the
// person gave it, and its host when it has none.
func savedHopName(prof profile.SSHProfile) string {
	if prof.Name != "" {
		return prof.Name
	}
	return prof.Options.Host
}

// routeJumpFor resolves the oracle's rendered ProxyJump chain against the
// saved connections. One hop that matches exactly one saved connection is a
// route our transport can dial; anything else — no match, several matches, or
// more than one hop, which a profile route cannot express — is the system's
// ssh to run, and the answer says so rather than guessing.
func (r *Resolver) routeJumpFor(hc *ssh.HostConfig) (jumpRoute, error) {
	if hc.ProxyJump == "" {
		return jumpRoute{}, nil
	}
	hops := proxyJumpHops(hc.ProxyJump)
	if len(hops) != 1 {
		return jumpRoute{refusal: refusal{reason: PlainReasonProxyJump}}, nil
	}
	hop := hops[0]
	oracle, err := r.oracleConfig(r.open.ctx, hop, "")
	if err != nil {
		return jumpRoute{refusal: refusal{reason: PlainReasonProxyJump}}, nil
	}
	matched, err := r.matchSaved(hop, oracle, true)
	if err != nil {
		return jumpRoute{}, err
	}
	switch len(matched) {
	case 1:
		return r.savedRoute(matched[0])
	default:
		return jumpRoute{refusal: refusal{reason: PlainReasonProxyJump}}, nil
	}
}

// matchSaved finds profiles that can supply credentials for the requested
// endpoint. OpenSSH defaults must come from a successful query for the
// candidate's own alias and explicit options.
func (r *Resolver) matchSaved(dest Destination, oracle oracleAnswer, hop bool) ([]string, error) {
	resolved := effectiveDestination(dest, oracle.config)
	profs, err := r.loadProfiles()
	if err != nil {
		return nil, fmt.Errorf("load profiles: %w", err)
	}
	groups, err := r.loadGroups()
	if err != nil {
		return nil, fmt.Errorf("load groups: %w", err)
	}
	var matched []string
	for _, p := range profs {
		// A jump profile is resolved again under its own Host. A different
		// name can match the hop's HostName and still resolve elsewhere.
		if hop && p.Options.Host != dest.Host {
			continue
		}
		if !hostMatches(p.Options.Host, dest.Host, oracle.config.HostName) {
			continue
		}
		eff, err := profile.ResolveEffectiveProfile(p, groups, profile.SparseSSHOptions{})
		if err != nil {
			// A broken cascade cannot establish a matching route.
			continue
		}
		candidate := profileDestination(eff, p.Options.Host)
		if (candidate.User != "" && candidate.User != resolved.User) ||
			(candidate.Port != 0 && candidate.Port != resolved.Port) {
			continue
		}
		if candidate.User != "" && candidate.Port != 0 ||
			r.matchesOpenSSHDefaults(candidate, dest, resolved, oracle, hop) {
			matched = append(matched, p.ID)
		}
	}
	sort.Strings(matched)
	return matched, nil
}

func (r *Resolver) matchesOpenSSHDefaults(candidate, dest, resolved Destination, oracle oracleAnswer, hop bool) bool {
	if !oracle.proven() || candidate.Host != dest.Host {
		return false
	}
	defaults := oracle
	if candidate != dest {
		// Quick Connect can ask once about the bare alias. A typed line
		// or a ProxyJump hop can also check defaults with a subset of the
		// explicit options. Cache each distinct question for the entire open.
		base := candidate.User == "" && candidate.Port == 0
		subset := (candidate.User == "" || candidate.User == dest.User) &&
			(candidate.Port == 0 || candidate.Port == dest.Port)
		if !base && !((hop || r.open.typed) && subset) {
			return false
		}
		var err error
		defaults, err = r.oracleConfig(r.open.ctx, candidate, "")
		if err != nil || !defaults.proven() || !strings.EqualFold(defaults.config.HostName, oracle.config.HostName) {
			return false
		}
	}
	candidate = effectiveDestination(candidate, defaults.config)
	return candidate.User == resolved.User && candidate.Port == resolved.Port
}

// plainRefusal is the closed table of §5.7, in one place, asked of one oracle
// answer. It answers the FIRST reason in a fixed order, so the same
// destination always reports the same reason.
//
// ownCredential says this connection authenticates with a credential the SAVED
// PROFILE holds, and it is why the two AUTHENTICATION rows are not asked at
// all. `IdentityAgent` and an identity file whose key is a security key
// describe how the machine's OpenSSH would sign — an agent socket, a FIDO key
// that needs a touch — and neither is read by a dial whose one credential is a
// stored secret: resolveCredential takes the stored key or the stored password
// before any discovery arm, so the agent is never opened and no identity file
// is offered. A destination is therefore not sent to the system's ssh over a
// policy nothing in our own dial consults.
//
// It is the LADDER's answer, never "a Vault reference exists": a profile that
// binds only a passphrase has a reference and no credential, so its dial falls
// to key discovery and the agent IS consulted. The arm is read through
// ssh.DialCredential — the table resolveCredential switches on — so the two
// cannot disagree about what such a profile does.
//
// The TRANSPORT rows stay, and they decide whether our dial can reach the host
// at all: a program instead of a socket, a certificate that is part of how a
// key is presented, a token provider that signs, a forward. None of them is
// about which credential signs, so a stored secret answers none of them.
func plainRefusal(hc *ssh.HostConfig, identities []string, ownCredential bool) PlainReason {
	if hc.ProxyCommand != "" {
		return PlainReasonProxyCommand
	}
	if hc.CertificateFile != "" {
		return PlainReasonCertificateFile
	}
	if hc.PKCS11Provider != "" {
		return PlainReasonPKCS11Provider
	}
	if !ownCredential {
		if hc.IdentityAgent != "" {
			return PlainReasonIdentityAgent
		}
		if securityKeyIdentity(identities) {
			return PlainReasonSecurityKey
		}
	}
	if len(hc.LocalForwards) > 0 || len(hc.RemoteForwards) > 0 || len(hc.DynamicForwards) > 0 || hc.ForwardX11 {
		return PlainReasonTypedOption
	}
	return ""
}

// securityKeyIdentity reports whether any key file the configuration names is
// a security key's, on disk.
//
// THE EXISTENCE CHECK IS LOAD-BEARING. ssh -G lists the default identity files
// when no IdentityFile applies, including id_ecdsa_sk and id_ed25519_sk on
// modern OpenSSH — so testing the NAME alone would send every connection to
// the system's ssh on a machine where those files do not exist. A key file
// that exists cannot be signed with by our transport; one that does not exist
// is not a key this connection has.
func securityKeyIdentity(identities []string) bool {
	for _, identity := range identities {
		if !isSecurityKeyPath(identity) {
			continue
		}
		if identityFileExists(identity) {
			return true
		}
	}
	return false
}

// hasNonSecurityKeyIdentity reports whether any non-security-key identity file
// in the list exists on disk. When OpenSSH only supplied its built-in defaults
// and the machine holds a regular key alongside a default *_sk file, our
// native transport can authenticate with the regular key instead of forcing
// Plain SSH.
func hasNonSecurityKeyIdentity(identities []string) bool {
	for _, identity := range identities {
		if isSecurityKeyPath(identity) {
			continue
		}
		if identityFileExists(identity) {
			return true
		}
	}
	return false
}

func isSecurityKeyPath(identity string) bool {
	name := strings.TrimSuffix(path.Base(identity), ".pub")
	return strings.HasSuffix(name, "_sk")
}

func identityFileExists(identity string) bool {
	if identity == "" {
		return false
	}
	info, err := os.Stat(identity)
	return err == nil && !info.IsDir()
}

// systemSSHReason names, for the person reading the refusal, WHY the
// destination is the system's ssh and not ours. The answer is only ever
// produced for a saved connection whose credential lives in the Vault, which
// the system's ssh cannot be handed — so the sentence has to carry the one
// fact that decides it, and not just the fact that something did.
//
// hop names the saved JUMP the row belongs to, and is empty when the row is the
// destination's own: a jump's `ProxyCommand` is not this host's, and a person
// told otherwise would go and look at the wrong block. hc is the answer the row
// was read from — the hop's for a hop.
//
// ONLY A DIRECTIVE'S NAME TRAVELS. A value can be a socket path, a program with
// its arguments, or a file path, and this string is rendered on a pane and
// collected in diagnostics: the name is the whole of what a person needs to
// change, and the value is the whole of what must not be published.
func systemSSHReason(hc *ssh.HostConfig, reason PlainReason, hop string) string {
	if reason == hostconn.PlainReasonUserRequested {
		return "this connection was opened with Open Plain, which runs the system's ssh"
	}
	directive := plainDirective(hc, reason)
	if hop != "" {
		return fmt.Sprintf("OpenSSH's configuration sets %s for the jump connection %s, which nocx's own transport does not implement", directive, hop)
	}
	return fmt.Sprintf("OpenSSH's configuration sets %s for this host, which nocx's own transport does not implement", directive)
}

// plainDirective names the OpenSSH directive behind a refusal. One row covers
// the four forwarding requests — the oracle resolves a typed -L/-R/-D and a
// configuration's own directive into the same answer — so that row reads the
// host configuration to name the one this host asked for.
func plainDirective(hc *ssh.HostConfig, reason PlainReason) string {
	switch reason {
	case PlainReasonProxyCommand:
		return "ProxyCommand"
	case PlainReasonProxyJump:
		return "ProxyJump"
	case PlainReasonCertificateFile:
		return "CertificateFile"
	case PlainReasonPKCS11Provider:
		return "PKCS11Provider"
	case PlainReasonIdentityAgent:
		return "IdentityAgent"
	case PlainReasonSecurityKey:
		return "IdentityFile, whose key is a security key"
	case PlainReasonTypedOption:
		switch {
		case len(hc.LocalForwards) > 0:
			return "LocalForward"
		case len(hc.RemoteForwards) > 0:
			return "RemoteForward"
		case len(hc.DynamicForwards) > 0:
			return "DynamicForward"
		case hc.ForwardX11:
			return "ForwardX11"
		}
		return "an option"
	}
	return string(reason)
}

type oracleQuery struct {
	dest     Destination
	identity string
}

type oracleAnswer struct {
	config *ssh.HostConfig
	exact  bool
}

type launchConfigResolver interface {
	ResolveLaunchConfig(context.Context, []string, string) (*ssh.HostConfig, error)
}

func (a oracleAnswer) proven() bool {
	return a.exact && a.config.HostName != "" && a.config.User != "" && a.config.Port > 0
}

// oracleConfig reuses questions within one open, including a hop's
// configuration when its matching profile becomes the jump route.
func (r *Resolver) oracleConfig(ctx context.Context, dest Destination, identity string) (oracleAnswer, error) {
	query := oracleQuery{dest: dest, identity: identity}
	if answer, ok := r.open.oracle[query]; ok {
		return answer, nil
	}
	answer, err := r.askOracleConfig(ctx, dest, identity)
	if err == nil {
		r.open.oracle[query] = answer
	}
	return answer, err
}

func (r *Resolver) askOracleConfig(ctx context.Context, dest Destination, identity string) (oracleAnswer, error) {
	host := dest.Host
	if err := validateDestination(host); err != nil {
		return oracleAnswer{}, err
	}
	if r.configResolver == nil {
		return oracleAnswer{config: &ssh.HostConfig{HostName: host}}, nil
	}
	resolve := r.configResolver.ResolveConfig
	oracle, exactLaunch := r.configResolver.(launchConfigResolver)
	forcePlain := r.open.forcePlain
	exact := dest.User == "" && dest.Port == 0
	if exactLaunch && (!exact || identity != "" || forcePlain) {
		args, argsErr := plainssh.LaunchArgs(proto.PlainSSHLaunch{
			Alias: host, User: dest.User, Port: dest.Port, IdentityFile: identity,
		})
		if argsErr == nil {
			exact = true
			resolve = func(ctx context.Context, host string) (*ssh.HostConfig, error) {
				return oracle.ResolveLaunchConfig(ctx, args, host)
			}
		} else if forcePlain {
			return oracleAnswer{}, argsErr
		}
		// The built-in transport can still open with a host-only lookup.
	}
	hc, err := resolve(ctx, host)
	if err != nil {
		log.From(ctx).Warn("ssh -G could not answer for a destination; resolving without the refusal table",
			"host", host, "error", err)
	}
	if hc == nil {
		return oracleAnswer{config: &ssh.HostConfig{HostName: host}}, nil
	}
	return oracleAnswer{config: hc, exact: exact && err == nil}, nil
}

// oracleArgv asks the oracle about one typed argv, once. A failed query
// leaves the original line with the shell.
func (r *Resolver) oracleArgv(ctx context.Context, argv []string) (oracleAnswer, error) {
	fallback := oracleAnswer{config: &ssh.HostConfig{HostName: oracleHostOf(argv)}}
	if r.configResolver == nil {
		return fallback, ssh.ErrSSHConfigFailed
	}
	hc, err := r.configResolver.ResolveArgv(ctx, argv)
	if err != nil {
		log.From(ctx).Warn("ssh -G could not answer for a typed line", "error", err)
	}
	if hc == nil {
		if err == nil {
			err = ssh.ErrSSHConfigFailed
		}
		return fallback, err
	}
	return oracleAnswer{config: hc, exact: err == nil}, err
}

// effective resolves a profile through the cascade the profile door uses.
func (r *Resolver) effective(prof profile.SSHProfile) (profile.EffectiveProfile, error) {
	groups, err := r.loadGroups()
	if err != nil {
		return profile.EffectiveProfile{}, fmt.Errorf("load groups: %w", err)
	}
	eff, err := profile.ResolveEffectiveProfile(prof, groups, profile.SparseSSHOptions{})
	if err != nil {
		return profile.EffectiveProfile{}, fmt.Errorf("resolve effective profile for %s: %w", prof.ID, err)
	}
	return eff, nil
}

// usesVaultCredential is the profile's BINDINGS: does it hold any secret at all,
// whichever method it chose. It answers "is a credential store needed", never
// "what will this dial sign with" — that is dialCredential's own question, and
// UsesVaultSecret the arm of it the system's ssh cannot be handed (ALX-3630).
func usesVaultCredential(opts profile.SSHProfileOptions) bool {
	return opts.PasswordSecret != "" || opts.KeySecret != "" || opts.KeyPassphraseSecret != ""
}

// dialCredential is the profile's chosen method and bound secrets in the four
// facts the dial's ladder is decided from. One mapping, so "what will this dial
// authenticate with" is asked about the same fields the dial is built from:
// buildConfigForHost assigns cfg through it and plainReason and plainAnswer
// read the ladder's arm from it. A passphrase alone is not a credential here —
// the ladder reaches it only with a key that owns it.
func dialCredential(opts profile.SSHProfileOptions) ssh.DialCredential {
	return ssh.DialCredential{
		Mode:             string(opts.Auth),
		KeySecretID:      credential.SecretID(opts.KeySecret),
		KeyFile:          opts.KeyPath,
		PasswordSecretID: credential.SecretID(opts.PasswordSecret),
	}
}

// presentedIdentity answers which key file the connection will actually
// offer, for the OpenSSH configuration question. A key path left behind by an
// earlier method is not a credential of a profile that has since chosen
// Password, and handing it to `ssh -G` made the refusal table see a security
// key the dial would never present — the profile then resolved to system SSH,
// which cannot use its vault password, so opening it from Connections failed
// while the same profile's Test (which does not consult the refusal table)
// passed. The chosen method decides; the key path is only its own when the
// method permits a key at all.
func presentedIdentity(opts profile.SSHProfileOptions) string {
	if opts.Auth.PresentsKey() {
		return opts.KeyPath
	}
	return ""
}

// profileUsesNonSecurityKeyAuth reports whether the profile's own options
// authenticate without relying on OpenSSH's default identity files (or name a
// non-security-key identity file of their own). A security key path counts only
// when the chosen method presents it: a profile that has moved to Password kept
// the `*_sk` path of its old method, and that path is not what it authenticates
// with.
func profileUsesNonSecurityKeyAuth(opts profile.SSHProfileOptions) bool {
	identity := presentedIdentity(opts)
	if identity != "" && isSecurityKeyPath(identity) {
		return false
	}
	if usesVaultCredential(opts) || identity != "" {
		return true
	}
	switch opts.Auth {
	case profile.AuthPassword, profile.AuthAgent, profile.AuthKeyboardInteractive:
		return true
	default:
		return false
	}
}

// plainReason is the refusal table asked with the credential this connection
// already knows it has — and only on a door where nocx chose that credential. A
// profile that owns its identity in the Vault is never sent to the system's ssh
// over what the machine's configuration would sign with (plainRefusal's
// ownCredential); for a connection whose credential is discovered instead, the
// rows stay and are refined by the identity-file rules below.
//
// A TYPED line is the person's own command, so it never asks this question with
// a saved connection's credential: what its arguments and the configuration say
// is what the person asked for.
func (r *Resolver) plainReason(hc *ssh.HostConfig, opts profile.SSHProfileOptions) PlainReason {
	if r.open.forcePlain {
		return hostconn.PlainReasonUserRequested
	}
	// A profile set to the AGENT method asks for the agent and nothing else, so a
	// configuration that refuses or relocates one is a refusal our dial cannot
	// satisfy even when the profile also carries a stored secret the ladder would
	// reach only after the agent. Every other method that OWNS a credential — a
	// stored password, a stored key, a key file with a stored passphrase — takes
	// the agent out of the dial entirely, and the ladder decides which of those
	// is the case (ssh.DialCredential.OwnsIdentity).
	ownCredential := !r.open.typed && usesVaultCredential(opts) && dialCredential(opts).OwnsIdentity()
	reason := plainRefusal(hc, hc.IdentityFiles, ownCredential)
	if reason == PlainReasonSecurityKey && (profileUsesNonSecurityKeyAuth(opts) || hasNonSecurityKeyIdentity(hc.IdentityFiles)) {
		// OpenSSH fills in its built-in identity defaults (including id_*_sk)
		// whenever no IdentityFile applies. When the profile declares its own
		// non-SK auth or a regular identity file exists on disk, only an
		// explicitly configured security key should force Plain SSH. Keep the
		// full list for identities-only and the native authentication ladder
		// downstream.
		if configured, err := hc.ConfiguredIdentityFiles(r.open.ctx); err == nil {
			reason = plainRefusal(hc, configured, ownCredential)
		}
	}
	if reason == "" && r.open.typed && hc.RemoteCommand != "" {
		return PlainReasonTypedOption
	}
	return reason
}

func (r *Resolver) plainAnswer(dest Destination, hc *ssh.HostConfig, ref refusal, prof *profile.SSHProfile) (Answer, error) {
	launch := &proto.PlainSSHLaunch{Alias: dest.Host, User: dest.User, Port: dest.Port}
	answer := Answer{Carrier: CarrierPlain, Host: dest.Host, Reason: ref.reason, HostConfig: hc, Plain: launch}
	if r.open.typed && !r.open.forcePlain {
		// The original shell runs the original line. Its plain verdict needs
		// no profile credentials and the helper must never launch it.
		return answer, nil
	}
	visited := make(map[string]bool)
	var jump string
	if prof != nil {
		eff, err := r.effective(*prof)
		if err != nil {
			return Answer{}, err
		}
		opts := eff.ResolvedOptions
		// THE CREDENTIAL THE DIAL WOULD CARRY IS THE ONE THE SYSTEM'S SSH CANNOT
		// BE HANDED (ALX-3630). A secret the profile kept from an earlier method
		// is not it: the ladder never reaches such a secret, so refusing on it
		// took a connection the system's ssh could open and failed it instead.
		//
		// And a person who pressed Open with plain ssh has asked for the
		// system's ssh ITSELF. That action exists to reach a host when ours
		// cannot, so it is the one open that never refuses over a credential:
		// OpenSSH signs with its own keys, its agent, or asks in the terminal,
		// and the Vault's secret simply stays unread.
		if !r.open.forcePlain && dialCredential(opts).UsesVaultSecret() {
			return Answer{}, fmt.Errorf("system SSH cannot use the connection's vault credential: %s; configure its identity in OpenSSH", systemSSHReason(ref.configOr(hc), ref.reason, ref.hop))
		}
		// The system's ssh is launched with the identity the profile presents.
		// A key path the chosen method filtered out is not that identity — the
		// same rule internal/ssh applies to the credential our own dial builds.
		if opts.Auth.PresentsKey() {
			launch.IdentityFile = opts.KeyPath
		}
		visited[prof.ID] = true
		jump = opts.JumpHost
	}
	if jump == "" && r.open.forcePlain {
		// This may be a saved hop selected for an alias's ProxyJump.
		// A retry must preserve that hop's effective profile route too.
		route, err := r.routeJumpFor(hc)
		if err != nil {
			return Answer{}, err
		}
		jump = route.profileID
	}
	for jump != "" {
		if visited[jump] {
			return Answer{}, errors.New("system SSH cannot use a cyclic profile jump route; configure the route in OpenSSH")
		}
		visited[jump] = true
		hop, err := r.findProfile(jump)
		if err != nil {
			return Answer{}, fmt.Errorf("system SSH cannot use this profile jump; configure the route in OpenSSH: %w", err)
		}
		eff, err := r.effective(hop)
		if err != nil {
			return Answer{}, err
		}
		opts := eff.ResolvedOptions
		// A forced plain open carries the route and no credential at any hop:
		// the system's ssh answers for each with its own configuration and its
		// own question, which is the whole of what the person asked for.
		// Otherwise a hop the launch cannot describe — its own key file, its
		// own method, or a secret only the Vault holds — is refused by name,
		// because `-J` carries a destination and nothing else.
		if !r.open.forcePlain && (dialCredential(opts).UsesVaultSecret() || opts.KeyPath != "" ||
			(opts.Auth != "" && opts.Auth != "auto")) {
			if ref.hop != "" && ref.hop == savedHopName(hop) {
				return Answer{}, fmt.Errorf("system SSH cannot carry the jump connection %s: %s", ref.hop,
					systemSSHReason(ref.configOr(hc), ref.reason, ref.hop))
			}
			return Answer{}, errors.New("system SSH cannot carry the profile jump credential; configure the route and identity in OpenSSH")
		}
		destination := profileDestination(eff, hop.Options.Host)
		launch.Jumps = append(launch.Jumps, proto.PlainSSHJump{Host: destination.Host, User: destination.User, Port: destination.Port})
		jump = opts.JumpHost
	}
	for i, j := 0, len(launch.Jumps)-1; i < j; i, j = i+1, j-1 {
		launch.Jumps[i], launch.Jumps[j] = launch.Jumps[j], launch.Jumps[i]
	}
	return answer, nil
}

func (a Answer) withAmbiguity(matched []string) Answer {
	if len(matched) > 1 {
		a.Ambiguous = matched
	}
	return a
}

// hostMatches compares a saved connection's stored host with a destination,
// on the spelling the person used and on the one the oracle answered.
func hostMatches(stored, typed, canonical string) bool {
	if stored == "" {
		return false
	}
	if strings.EqualFold(stored, typed) {
		return true
	}
	return canonical != "" && strings.EqualFold(stored, canonical)
}

// proxyJumpHops reads the oracle's rendered ProxyJump chain
// ("user@bastion:2222,user@inner") back into destinations.
func proxyJumpHops(chain string) []Destination {
	var hops []Destination
	for _, raw := range strings.Split(chain, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		dest := Destination{Host: raw}
		if at := strings.LastIndex(raw, "@"); at >= 0 {
			dest.User, dest.Host = raw[:at], raw[at+1:]
		}
		if host, port, err := net.SplitHostPort(dest.Host); err == nil {
			dest.Host = host
			if n, err := strconv.Atoi(port); err == nil {
				dest.Port = n
			}
		}
		hops = append(hops, dest)
	}
	return hops
}

// validateDestination refuses a host that ssh would read as an option
// (IsOptionLikeHost) and a host that names nothing.
func validateDestination(host string) error {
	if strings.TrimSpace(host) == "" {
		return fmt.Errorf("%w: the destination names no host", ErrNoDestination)
	}
	if ssh.IsOptionLikeHost(host) {
		return fmt.Errorf("destination %q must not begin with a dash", host)
	}
	return nil
}

// oracleHostOf is the destination positional of an oracle argv: the last
// element, which is what the configuration is resolved for.
func oracleHostOf(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	return argv[len(argv)-1]
}

// defaultSSHPort is ssh's own default. It is spelled here rather than read off
// a profile because a resolution answers about a connection, not about a
// stored preference.
const defaultSSHPort = 22
