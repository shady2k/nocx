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
	// StoredRoute is used only when the named profile has been deleted.
	StoredRoute *Destination
	// Restore keeps a stored destination independent of profiles created since it was opened.
	Restore bool
	// OpenPlain is the explicit action on a failed pane.
	OpenPlain bool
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

// ResolveConnection is the one entry (design §5.7). It asks `ssh -G` at most
// once for the connection it answers — never a second time about the
// HostName the first answer produced, which is how an alias's own Port and
// IdentityFile were lost (nocx-u0yy1).
//
// An oracle that cannot answer degrades rather than refuses: the answer is
// built from what is known, with a warning, because a host has to open
// somehow. Only an oracle that answers lets the refusal table decide.
func (r *Resolver) ResolveConnection(ctx context.Context, req Request) (Answer, error) {
	attempt := *r
	attempt.open = &resolutionAttempt{ctx: ctx, forcePlain: req.OpenPlain}
	r = &attempt
	var answer Answer
	var err error
	switch {
	case req.ProfileID != "" && req.Destination == nil && req.Typed == nil:
		answer, err = r.resolveSaved(ctx, req.ProfileID)
		if errors.Is(err, ErrProfileNotFound) && req.StoredRoute != nil {
			answer, err = r.resolveDestination(ctx, *req.StoredRoute, false)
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
	hc, err := r.oracleConfig(ctx, dest, eff.ResolvedOptions.KeyPath)
	if err != nil {
		return Answer{}, err
	}
	answer, err := r.answerForSaved(&prof, hc, dest, true)
	if err == nil {
		answer.ProfileID = prof.ID
	}
	return answer, err
}

// resolveDestination answers an ad-hoc host: the oracle's own reading of the
// alias, and the credential of a saved connection only when exactly one
// matches the destination by host, account and port (design §5.7).
func (r *Resolver) resolveDestination(ctx context.Context, dest Destination, matchProfiles bool) (Answer, error) {
	hc, err := r.oracleConfig(ctx, dest, "")
	if err != nil {
		return Answer{}, err
	}
	return r.answerForDestination(dest, hc, matchProfiles)
}

func (r *Resolver) answerForDestination(dest Destination, hc *ssh.HostConfig, matchProfiles bool) (Answer, error) {
	resolved := effectiveDestination(dest, hc)
	var matched []string
	if matchProfiles {
		var matchErr error
		matched, matchErr = r.matchSaved(dest, hc)
		if matchErr != nil {
			return Answer{}, matchErr
		}
	}
	if reason := r.plainReason(hc); reason != "" {
		answer, err := r.plainAnswer(dest, hc, reason, nil)
		return answer.withAmbiguity(matched), err
	}
	if len(matched) == 1 {
		prof, err := r.findProfile(matched[0])
		if err != nil {
			return Answer{}, err
		}
		// The saved connection supplies its credentials and the oracle
		// snapshot belongs to the name the person opened.
		return r.answerForSaved(&prof, hc, dest, false)
	}
	answer, err := r.answerForAdHoc(hc, dest, resolved)
	return answer.withAmbiguity(matched), err
}

// resolveTyped uses the oracle answer for the exact typed argv. An explicit
// identity takes precedence over a saved credential.
func (r *Resolver) resolveTyped(ctx context.Context, plan TypedPlan) (Answer, error) {
	if err := validateDestination(plan.Destination.Host); err != nil {
		return Answer{}, err
	}
	hc, err := r.oracleArgv(ctx, plan.Argv)
	if err != nil {
		return Answer{}, err
	}
	answer, err := r.answerForDestination(plan.Destination, hc, plan.IdentityFile == "")
	if err != nil || plan.IdentityFile == "" {
		return answer, err
	}
	if answer.Plain != nil {
		answer.Plain.IdentityFile = plan.IdentityFile
	} else {
		answer.Config.KeyFile = plan.IdentityFile
	}
	return answer, nil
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
func (r *Resolver) answerForSaved(prof *profile.SSHProfile, hc *ssh.HostConfig, dest Destination, ownsRoute bool) (Answer, error) {
	if reason := r.plainReason(hc); reason != "" {
		return r.plainAnswer(dest, hc, reason, prof)
	}
	resolveJump := r.routeJumpFor
	if ownsRoute {
		resolveJump = func(hc *ssh.HostConfig) (jumpRoute, error) { return r.routeJump(prof, hc) }
	}
	route, err := resolveJump(hc)
	if err != nil {
		return Answer{}, err
	}
	if route.reason != "" {
		if !ownsRoute {
			prof = nil
		}
		return r.plainAnswer(dest, hc, route.reason, prof)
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
	if route.reason != "" {
		return r.plainAnswer(dest, hc, route.reason, nil)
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
		return jumpRoute{profileID: eff.ResolvedOptions.JumpHost}, nil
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
	matched, err := r.matchSaved(hop, nil)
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

// matchSaved finds the profiles whose host, account and port match the
// requested endpoint. The oracle can supply defaults only for the alias it
// was asked about and only for fields its invocation did not override.
func (r *Resolver) matchSaved(dest Destination, hc *ssh.HostConfig) ([]string, error) {
	resolved := dest
	var canonicalHost string
	if hc != nil {
		resolved = effectiveDestination(dest, hc)
		canonicalHost = hc.HostName
	}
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
		if !hostMatches(p.Options.Host, dest.Host, canonicalHost) {
			continue
		}
		eff, err := profile.ResolveEffectiveProfile(p, groups, profile.SparseSSHOptions{})
		if err != nil {
			// A profile the cascade cannot resolve cannot be the one this
			// destination means: matching reads stored options only, and a
			// broken profile is refused by its own resolution, not turned
			// into a second answer here.
			continue
		}
		candidate := profileDestination(eff, p.Options.Host)
		if candidate.User == "" || candidate.Port == 0 {
			// A degraded oracle can still report the local user. Only a
			// complete endpoint can establish OpenSSH's defaults.
			if hc == nil || hc.User == "" || hc.Port <= 0 || !strings.EqualFold(candidate.Host, dest.Host) {
				continue
			}
			if candidate.User == "" && dest.User != "" {
				continue
			}
			if candidate.Port == 0 && dest.Port != 0 {
				continue
			}
			candidate = effectiveDestination(candidate, hc)
		}
		if candidate.User != resolved.User || candidate.Port != resolved.Port {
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
func (r *Resolver) oracleConfig(ctx context.Context, dest Destination, identity string) (*ssh.HostConfig, error) {
	host := dest.Host
	if err := validateDestination(host); err != nil {
		return nil, err
	}
	if r.configResolver == nil {
		return &ssh.HostConfig{HostName: host}, nil
	}
	resolve := r.configResolver.ResolveConfig
	oracle, exact := r.configResolver.(interface {
		ResolveLaunchConfig(context.Context, []string, string) (*ssh.HostConfig, error)
	})
	forcePlain := r.open != nil && r.open.forcePlain
	if exact && (dest.User != "" || dest.Port != 0 || identity != "" || forcePlain) {
		args, argsErr := plainssh.LaunchArgs(proto.PlainSSHLaunch{
			Alias: host, User: dest.User, Port: dest.Port, IdentityFile: identity,
		})
		if argsErr == nil {
			resolve = func(ctx context.Context, host string) (*ssh.HostConfig, error) {
				return oracle.ResolveLaunchConfig(ctx, args, host)
			}
		} else if forcePlain {
			return nil, argsErr
		}
		// The helper's argv rules also cover OpenSSH's proxy command
		// expansion. The built-in transport can still use its host lookup
		// for a destination outside those rules.
	}
	hc, err := resolve(ctx, host)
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

func (r *Resolver) plainReason(hc *ssh.HostConfig) PlainReason {
	if r.open.forcePlain {
		return hostconn.PlainReasonUserRequested
	}
	reason, _ := plainRefusal(hc)
	return reason
}

func (r *Resolver) plainAnswer(dest Destination, hc *ssh.HostConfig, reason PlainReason, prof *profile.SSHProfile) (Answer, error) {
	launch := &proto.PlainSSHLaunch{Alias: dest.Host, User: dest.User, Port: dest.Port}
	answer := Answer{Carrier: CarrierPlain, Host: dest.Host, Reason: reason, HostConfig: hc, Plain: launch}
	visited := make(map[string]bool)
	var jump string
	if prof != nil {
		eff, err := r.effective(*prof)
		if err != nil {
			return Answer{}, err
		}
		opts := eff.ResolvedOptions
		if opts.PasswordSecret != "" || opts.KeySecret != "" || opts.KeyPassphraseSecret != "" {
			return Answer{}, errors.New("system SSH cannot use the connection's vault credential; configure its identity in OpenSSH")
		}
		launch.IdentityFile = opts.KeyPath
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
		if opts.PasswordSecret != "" || opts.KeySecret != "" || opts.KeyPassphraseSecret != "" || opts.KeyPath != "" ||
			(opts.Auth != "" && opts.Auth != "auto") {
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
