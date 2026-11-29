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

	"github.com/shady2k/nocx/internal/log"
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

// PlainReason is why a destination resolved to the system's ssh. It is a
// closed set: a surface renders these, so a new one is a decision, not a
// message.
type PlainReason string

const (
	// PlainReasonTypedOption is an option the line or its configuration asks
	// ssh for which our transport does not implement: a local, remote or
	// dynamic forward, or X11 forwarding. The oracle is the one party that
	// resolves both the typed -L/-R/-D and a configuration's LocalForward, so
	// the refusal reads the oracle's answer rather than parsing the line a
	// second time.
	PlainReasonTypedOption PlainReason = "typed-option"
	// PlainReasonProxyCommand is a destination reached by running a program
	// instead of opening our own TCP connection.
	PlainReasonProxyCommand PlainReason = "proxy-command"
	// PlainReasonProxyJump is a ProxyJump chain that does not resolve to saved
	// connections, one per hop. Our transport reaches a host through the jump
	// hosts a saved connection names, so a chain that names anything else —
	// including a multi-hop chain, which a profile route cannot express yet —
	// is the system's ssh to run.
	PlainReasonProxyJump PlainReason = "proxy-jump-unresolvable"
	// PlainReasonCertificateFile is a host certificate the configuration
	// loads; the certificate is part of how a key is presented, and our auth
	// chain does not build it.
	PlainReasonCertificateFile PlainReason = "certificate-file"
	// PlainReasonPKCS11Provider is a hardware-token provider library that
	// signs where our transport cannot.
	PlainReasonPKCS11Provider PlainReason = "pkcs11-provider"
	// PlainReasonIdentityAgent is an explicit IdentityAgent: a socket of the
	// configuration's choosing, or an explicit "none". Either is a policy
	// about signing that a transport using the default agent cannot honour.
	PlainReasonIdentityAgent PlainReason = "identity-agent"
	// PlainReasonSecurityKey is an identity file on disk whose key is a
	// security key (a FIDO `sk-` key). Signing with it needs a touch the file
	// itself cannot answer, so the system's ssh runs the login.
	PlainReasonSecurityKey PlainReason = "sk-identity-file"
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

// TypedPlan is the renderer's reading of an interactive `ssh` line, which is
// the only place the line's grammar is understood (frontend/src/ssh-transition.ts
// keeps those refusals, design §5.7).
type TypedPlan struct {
	// Destination is the host, account and port the line named, with the
	// typed -p and -l already folded in.
	Destination Destination
	// IdentityFile is the key the line named with -i, and it is EMPTY when
	// the line named none. An explicit identity WINS over a saved
	// connection's credential and yields no profile id (design §5.7).
	IdentityFile string
	// Argv is the `ssh -G` oracle argv the line's plan built:
	// ["ssh", "-G", ...options, destination]. It is the exact question the
	// line asks of ssh, so the answer describes the configuration the line
	// will actually run (nocx-c5az).
	Argv []string
}

// Request is one ask of the resolver. Exactly one field is set.
type Request struct {
	// ProfileID names a saved connection.
	ProfileID string
	// Destination is an ad-hoc host with no saved connection behind it.
	Destination *Destination
	// Typed is a rendered typed-ssh plan.
	Typed *TypedPlan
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
	Config *ssh.ConnectConfig
	// Identities are the key files the configuration names for this
	// destination, in the order ssh would offer them. They are reported and
	// not copied into Config.KeyFile: the list is what ssh -G answers, and a
	// discovered default turned into a named credential would be offered
	// alone (the direct-host path's own rule).
	Identities []string
	// ProfileID is the saved connection this destination resolved to, empty
	// when no saved connection matched — a typed identity, an ambiguous
	// destination, or an ad-hoc host.
	ProfileID string
	// Ambiguous names every saved connection that matched the destination
	// when more than one did. No credential is applied in that case, and the
	// answer says so instead of choosing (design §5.7).
	Ambiguous []string
	// Reason is why the system's ssh is the carrier; set exactly when
	// Carrier is CarrierPlain.
	Reason PlainReason
}

// ResolveConnection is the one entry (design §5.7). It asks `ssh -G` at most
// once for the connection it answers — never a second time about the
// HostName the first answer produced, which is how an alias's own Port and
// IdentityFile were lost (nocx-u0yy1).
//
// An oracle that cannot answer degrades rather than refuses: the answer is
// built from what is known, with a warning, because a host has to open
// somehow. Only an oracle that answers lets the refusal table decide.
func (r *Resolver) ResolveConnection(ctx context.Context, req Request) (Answer, error) {
	switch {
	case req.ProfileID != "" && req.Destination == nil && req.Typed == nil:
		return r.resolveSaved(ctx, req.ProfileID)
	case req.Typed != nil && req.ProfileID == "" && req.Destination == nil:
		return r.resolveTyped(ctx, *req.Typed)
	case req.Destination != nil && req.ProfileID == "" && req.Typed == nil:
		return r.resolveDestination(ctx, *req.Destination)
	default:
		return Answer{}, ErrNoDestination
	}
}

// resolveSaved answers a saved connection: its credential and its route,
// through the profile door's own resolution, with the refusal table asked of
// the same oracle answer.
func (r *Resolver) resolveSaved(ctx context.Context, profileID string) (Answer, error) {
	prof, err := r.findProfile(profileID)
	if err != nil {
		return Answer{}, err
	}
	hc, err := r.oracleConfig(ctx, prof.Options.Host)
	if err != nil {
		return Answer{}, err
	}
	return r.answerForSaved(ctx, &prof, hc, prof.Options.Host)
}

// resolveDestination answers an ad-hoc host: the oracle's own reading of the
// alias, and the credential of a saved connection only when exactly one
// matches the destination by host, account and port (design §5.7).
func (r *Resolver) resolveDestination(ctx context.Context, dest Destination) (Answer, error) {
	if err := validateDestination(dest.Host); err != nil {
		return Answer{}, err
	}
	hc, err := r.oracleConfig(ctx, dest.Host)
	if err != nil {
		return Answer{}, err
	}

	port := dest.Port
	if port <= 0 {
		port = hc.Port
	}
	if port <= 0 {
		port = defaultSSHPort
	}
	user := dest.User
	if user == "" {
		user = hc.User
	}

	resolved := Destination{Host: dest.Host, User: user, Port: port}
	matched, err := r.matchSaved(resolved, hc.HostName)
	if err != nil {
		return Answer{}, err
	}
	if len(matched) == 1 {
		prof, err := r.findProfile(matched[0])
		if err != nil {
			return Answer{}, err
		}
		// NO SECOND `ssh -G` FOR THE PROFILE'S OWN SPELLING (nocx-u0yy1): the
		// person named this destination and the one question this resolution
		// is allowed was about it. The saved connection supplies the
		// credential; the destination supplies the endpoint.
		return r.answerForSaved(ctx, &prof, hc, dest.Host)
	}

	if reason, plain := plainRefusal(hc); plain {
		return plainAnswer(dest.Host, reason).withAmbiguity(matched), nil
	}
	answer, err := r.answerForAdHoc(hc, resolved)
	if err != nil {
		return Answer{}, err
	}
	answer.Ambiguous = matched
	return answer, nil
}

// resolveTyped answers a typed `ssh` line: the oracle's answer for the exact
// argv the line's plan built, the typed identity's precedence over a saved
// credential, and the same refusal table.
func (r *Resolver) resolveTyped(ctx context.Context, plan TypedPlan) (Answer, error) {
	if err := validateDestination(plan.Destination.Host); err != nil {
		return Answer{}, err
	}
	hc, err := r.oracleArgv(ctx, plan.Argv)
	if err != nil {
		return Answer{}, err
	}

	port := plan.Destination.Port
	if port <= 0 {
		port = hc.Port
	}
	if port <= 0 {
		port = defaultSSHPort
	}
	user := plan.Destination.User
	if user == "" {
		user = hc.User
	}
	dest := Destination{Host: plan.Destination.Host, User: user, Port: port}

	// An explicit typed identity wins and yields NO profile (design §5.7):
	// the person said which key, and a saved connection's credential would
	// be a second answer to a question already answered.
	if plan.IdentityFile == "" {
		matched, err := r.matchSaved(dest, hc.HostName)
		if err != nil {
			return Answer{}, err
		}
		if len(matched) == 1 {
			prof, err := r.findProfile(matched[0])
			if err != nil {
				return Answer{}, err
			}
			// The typed argv is the one question asked, always: re-asking
			// about the profile's own spelling would be a second `ssh -G` and
			// would lose what the line's options said (nocx-u0yy1).
			return r.answerForSaved(ctx, &prof, hc, dest.Host)
		}
		if reason, plain := plainRefusal(hc); plain {
			return plainAnswer(plan.Destination.Host, reason).withAmbiguity(matched), nil
		}
		answer, err := r.answerForAdHoc(hc, dest)
		if err != nil {
			return Answer{}, err
		}
		answer.Ambiguous = matched
		return answer, nil
	}

	if reason, plain := plainRefusal(hc); plain {
		return plainAnswer(plan.Destination.Host, reason), nil
	}
	answer, err := r.answerForAdHoc(hc, dest)
	if err != nil {
		return Answer{}, err
	}
	// The typed identity is the credential: without it in the configuration
	// the dial would fall back to whatever it discovers, which is exactly the
	// second answer the person already gave (design §5.7).
	answer.Config.KeyFile = plan.IdentityFile
	return answer, nil
}

// answerForSaved is the saved-connection answer for an oracle answer already
// obtained. dialHost is the name the connection is dialled through: the
// profile's own when the person opened it by id, and the destination they named
// when a saved connection only supplied the credential — an alias stays the
// alias, because that is the name its settings are keyed by (nocx-u0yy1).
func (r *Resolver) answerForSaved(ctx context.Context, prof *profile.SSHProfile, hc *ssh.HostConfig, dialHost string) (Answer, error) {
	route, err := r.routeJump(prof, hc)
	if err != nil {
		return Answer{}, err
	}
	if reason, plain := plainRefusal(hc); plain {
		return plainAnswer(dialHost, reason).withProfile(prof.ID), nil
	}
	if route.reason != "" {
		return plainAnswer(dialHost, route.reason).withProfile(prof.ID), nil
	}

	cfg, err := r.buildConfigForHost(prof, map[string]bool{prof.ID: true}, hc.HostName, route.profileID)
	if err != nil {
		return Answer{}, err
	}
	return Answer{
		Carrier:    CarrierOurs,
		Host:       dialHost,
		Config:     cfg,
		Identities: hc.IdentityFiles,
		ProfileID:  prof.ID,
	}, nil
}

// answerForAdHoc is the answer for a destination no saved connection takes:
// the oracle's own endpoint, and a configuration with no credential — the
// system's keys, the agent, and the prompt rung are what authenticate it.
func (r *Resolver) answerForAdHoc(hc *ssh.HostConfig, resolved Destination) (Answer, error) {
	route, err := r.routeJumpFor(hc)
	if err != nil {
		return Answer{}, err
	}
	if route.reason != "" {
		return plainAnswer(resolved.Host, route.reason), nil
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
		Identities: hc.IdentityFiles,
	}, nil
}

// jumpRoute is what a destination's route resolved to: either a single saved
// connection the chain names, or the reason the chain is not ours to run.
type jumpRoute struct {
	profileID string
	reason    PlainReason
}

// routeJump decides a saved connection's route. A profile that names its own
// jump host owns its route, and the configuration's ProxyJump is not asked
// about it; a profile that names none takes the configuration's ProxyJump when
// it resolves to a saved connection.
func (r *Resolver) routeJump(prof *profile.SSHProfile, hc *ssh.HostConfig) (jumpRoute, error) {
	eff, err := r.effective(*prof)
	if err != nil {
		return jumpRoute{}, err
	}
	if eff.ResolvedOptions.JumpHost != "" {
		return jumpRoute{}, nil
	}
	return r.routeJumpFor(hc)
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
		return jumpRoute{reason: PlainReasonProxyJump}, nil
	}
	hop := hops[0]
	matched, err := r.matchSaved(hop, "")
	if err != nil {
		return jumpRoute{}, err
	}
	switch len(matched) {
	case 1:
		return jumpRoute{profileID: matched[0]}, nil
	default:
		return jumpRoute{reason: PlainReasonProxyJump}, nil
	}
}

// matchSaved answers the saved connections a destination matches by host,
// account and port (design §5.7). The host is compared both as the person
// named it and as the oracle canonicalized it, because a saved connection may
// have been stored either way and neither spelling is more true than the
// other; the account and port are compared on the values the connection will
// actually dial, which is what the profile cascade resolves to.
func (r *Resolver) matchSaved(dest Destination, canonicalHost string) ([]string, error) {
	profs, err := r.profiles.LoadProfiles()
	if err != nil {
		return nil, fmt.Errorf("load profiles: %w", err)
	}
	groups, err := r.groups.LoadGroups()
	if err != nil {
		return nil, fmt.Errorf("load groups: %w", err)
	}
	var matched []string
	for _, p := range profs {
		eff, err := profile.ResolveEffectiveProfile(p, groups, profile.SparseSSHOptions{})
		if err != nil {
			// A profile the cascade cannot resolve cannot be the one this
			// destination means: matching reads stored options only, and a
			// broken profile is refused by its own resolution, not turned
			// into a second answer here.
			continue
		}
		if !hostMatches(p.Options.Host, dest.Host, canonicalHost) {
			continue
		}
		if eff.ResolvedOptions.User != dest.User {
			continue
		}
		port := eff.ResolvedOptions.Port
		if port <= 0 {
			port = defaultSSHPort
		}
		if port != dest.Port {
			continue
		}
		matched = append(matched, p.ID)
	}
	sort.Strings(matched)
	return matched, nil
}

// plainRefusal is the closed table of §5.7, in one place, asked of one oracle
// answer. It answers the FIRST reason in a fixed order, so the same
// destination always reports the same reason.
func plainRefusal(hc *ssh.HostConfig) (PlainReason, bool) {
	if hc.ProxyCommand != "" {
		return PlainReasonProxyCommand, true
	}
	if hc.CertificateFile != "" {
		return PlainReasonCertificateFile, true
	}
	if hc.PKCS11Provider != "" {
		return PlainReasonPKCS11Provider, true
	}
	if hc.IdentityAgent != "" {
		return PlainReasonIdentityAgent, true
	}
	if securityKeyIdentity(hc.IdentityFiles) {
		return PlainReasonSecurityKey, true
	}
	if len(hc.LocalForwards) > 0 || len(hc.RemoteForwards) > 0 || len(hc.DynamicForwards) > 0 || hc.ForwardX11 {
		return PlainReasonTypedOption, true
	}
	return "", false
}

// securityKeyIdentity reports whether any key file the configuration names is
// a security key's, on disk.
//
// THE EXISTENCE CHECK IS LOAD-BEARING. ssh -G always lists the default identity
// files, and the defaults include id_ecdsa_sk and id_ed25519_sk on every
// modern OpenSSH — so testing the NAME alone would send every connection to
// the system's ssh on a machine where those files do not exist. A key file
// that exists cannot be signed with by our transport; one that does not exist
// is not a key this connection has.
func securityKeyIdentity(identities []string) bool {
	for _, identity := range identities {
		name := strings.TrimSuffix(path.Base(identity), ".pub")
		if !strings.HasSuffix(name, "_sk") {
			continue
		}
		if _, err := os.Stat(identity); err == nil {
			return true
		}
	}
	return false
}

// oracleConfig asks the oracle about one host: the alias as given, once.
func (r *Resolver) oracleConfig(ctx context.Context, host string) (*ssh.HostConfig, error) {
	if err := validateDestination(host); err != nil {
		return nil, err
	}
	if r.configResolver == nil {
		return &ssh.HostConfig{HostName: host}, nil
	}
	hc, err := r.configResolver.ResolveConfig(ctx, host)
	if err != nil {
		// A degraded oracle is not a refusal: the connection still opens,
		// and the refusal table simply has nothing to say about it. The
		// resolver's own logger reports the condition once; this line names
		// the destination it was about.
		log.From(ctx).Warn("ssh -G could not answer for a destination; resolving without the refusal table",
			"host", host, "error", err)
	}
	if hc == nil {
		return &ssh.HostConfig{HostName: host}, nil
	}
	return hc, nil
}

// oracleArgv asks the oracle about one typed argv, once.
func (r *Resolver) oracleArgv(ctx context.Context, argv []string) (*ssh.HostConfig, error) {
	if r.configResolver == nil {
		return &ssh.HostConfig{HostName: oracleHostOf(argv)}, nil
	}
	hc, err := r.configResolver.ResolveArgv(ctx, argv)
	if err != nil {
		log.From(ctx).Warn("ssh -G could not answer for a typed line; resolving without the refusal table",
			"error", err)
	}
	if hc == nil {
		return &ssh.HostConfig{HostName: oracleHostOf(argv)}, nil
	}
	return hc, nil
}

// effective resolves a profile through the cascade the profile door uses.
func (r *Resolver) effective(prof profile.SSHProfile) (profile.EffectiveProfile, error) {
	groups, err := r.groups.LoadGroups()
	if err != nil {
		return profile.EffectiveProfile{}, fmt.Errorf("load groups: %w", err)
	}
	eff, err := profile.ResolveEffectiveProfile(prof, groups, profile.SparseSSHOptions{})
	if err != nil {
		return profile.EffectiveProfile{}, fmt.Errorf("resolve effective profile for %s: %w", prof.ID, err)
	}
	return eff, nil
}

// plainAnswer is the answer for a destination the system's ssh must run.
func plainAnswer(host string, reason PlainReason) Answer {
	return Answer{Carrier: CarrierPlain, Host: host, Reason: reason}
}

func (a Answer) withProfile(profileID string) Answer {
	a.ProfileID = profileID
	return a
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
		if dest.Port <= 0 {
			dest.Port = defaultSSHPort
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
