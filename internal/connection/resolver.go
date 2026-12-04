// Package connection resolves profile IDs into SSH connect configurations.
// It is the single point where a profile ID becomes a concrete host, user, auth
// method and (through the credential store) a late-bound password.
//
// Nothing in the transport, session or SSH layer carries plaintext after the
// resolver is wired in: passwords stay in the credential store until the SSH
// auth chain pulls them at connect time.
package connection

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/ssh"
)

// Resolver maps profile IDs to ssh.ConnectConfig with credential wiring.
type Resolver struct {
	open     *resolutionAttempt
	profiles profile.ProfileRepository
	groups   profile.GroupRepository
	secrets  credential.Resolver
	// configResolver resolves ~/.ssh/config directives using ssh -G.
	// Injected at the composition root, shared with the RealClient so both
	// sides of the authorization comparison go through the same resolution.
	// When nil, host resolution is a no-op (original host returned as-is).
	configResolver ssh.ConfigResolver
	// remoteInstaller publishes the integration bundle over SFTP for a
	// saved connection in an integrating mode (P8's carrier). Wired at the
	// composition root; nil means no publish happens.
	remoteInstaller ssh.RemoteInstaller
	// asker is the transport's wire ask for a connection password. When
	// nil, no password prompt is ever raised (direct-host opens, tests
	// without the ask wired) and password-capable profiles behave as they
	// did before.
	asker func(ctx context.Context, req ssh.PasswordRequest) (ssh.PasswordAnswer, error)
	// creator is the vault's named-create surface the remember path uses.
	// When nil, a remember answer fails loudly instead of silently
	// degrading to use-once.
	creator SecretCreator
}

// WithRemoteInstaller attaches the SFTP carrier that publishes the
// integration bundle on a saved connection (nocx-mlm7 P8). The composition
// root adapts shellintegration.Impl through the ssh.RemoteInstaller
// interface; this option is how every ConnectConfig the resolver builds for
// a saved profile carries it. Direct-host opens (no profile) never receive
// it — nocx owns the transport only on the saved-connection path.
func WithRemoteInstaller(ri ssh.RemoteInstaller) ResolverOption {
	return func(r *Resolver) { r.remoteInstaller = ri }
}

// ResolverOption configures the Resolver.
type ResolverOption func(*Resolver)

// WithPasswordAsker attaches the transport's connection-password ask: the
// wire request/response that raises the prompt and blocks for the answer.
// Wired from the transport at the composition root. The Resolver wraps it
// with the remember logic.
func WithPasswordAsker(fn func(ctx context.Context, req ssh.PasswordRequest) (ssh.PasswordAnswer, error)) ResolverOption {
	return func(r *Resolver) { r.asker = fn }
}

// WithSecretCreator attaches the vault's named-create surface the remember
// path uses to store an accepted password (ADR-0016 names, ADR-0017
// references). The vault implements it; wired at the composition root.
func WithSecretCreator(cr SecretCreator) ResolverOption {
	return func(r *Resolver) { r.creator = cr }
}

func WithConfigResolver(resolver ssh.ConfigResolver) ResolverOption {
	return func(r *Resolver) { r.configResolver = resolver }
}

// NewResolver creates a profile resolver with one stanced credential seam.
func NewResolver(pr profile.ProfileRepository, gr profile.GroupRepository, secrets credential.Resolver, opts ...ResolverOption) *Resolver {
	r := &Resolver{
		profiles: pr,
		groups:   gr,
		secrets:  secrets,
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Resolve maps a profile ID to a Resolved ready for SSH connection.
// The returned config has:
//   - Host from the profile (for ~/.ssh/config alias resolution)
//   - User/AuthMode/KeyPath from the effective profile (profile + group
//     inheritance + global defaults)
//   - SecretStore + the bound secret references wired for late-bound
//     password/key/passphrase resolution (ADR-0017 §1)
//   - Jump host fields resolved recursively (with cycle detection)
//   - KeepaliveInterval/ReadyTimeout/AgentForward from the
//     effective profile
//   - AuthorizedEndpoint from the profile's Host, resolved through
//     ~/.ssh/config to the canonical hostname (not the alias). The secret is
//     authorized for this resolved endpoint, verified at connect time
//     against the freshly-resolved dial target.
//
// Passwords are never set as plaintext on the returned config.
func (r *Resolver) Resolve(profileID string) (host string, cfg *ssh.ConnectConfig, err error) {
	prof, err := r.findProfile(profileID)
	if err != nil {
		return "", nil, err
	}
	visited := map[string]bool{profileID: true}
	cfg, err = r.buildConfig(&prof, visited)
	if err != nil {
		return "", nil, err
	}

	return prof.Options.Host, cfg, nil
}

// resolutionAttempt keeps a single view of the profile and group stores for one open.
type resolutionAttempt struct {
	ctx          context.Context
	forcePlain   bool
	typed        bool
	explicitJump bool
	profiles     func() ([]profile.SSHProfile, error)
	groups       func() ([]profile.ProfileGroup, error)
	oracle       map[oracleQuery]oracleAnswer
}

func (r *Resolver) loadProfiles() ([]profile.SSHProfile, error) {
	if r.open == nil {
		return r.profiles.LoadProfiles()
	}
	if r.open.profiles == nil {
		r.open.profiles = sync.OnceValues(r.profiles.LoadProfiles)
	}
	return r.open.profiles()
}

func (r *Resolver) loadGroups() ([]profile.ProfileGroup, error) {
	if r.open == nil {
		return r.groups.LoadGroups()
	}
	if r.open.groups == nil {
		r.open.groups = sync.OnceValues(r.groups.LoadGroups)
	}
	return r.open.groups()
}

// findProfile loads the profile by ID from the store.
func (r *Resolver) findProfile(id string) (profile.SSHProfile, error) {
	profs, err := r.loadProfiles()
	if err != nil {
		return profile.SSHProfile{}, fmt.Errorf("load profiles: %w", err)
	}
	for _, p := range profs {
		if p.ID == id {
			return p, nil
		}
	}
	return profile.SSHProfile{}, fmt.Errorf("profile %s: %w", id, ErrProfileNotFound)
}

// There is no keepalive default HERE, and that is deliberate (design §5.3).
// The cadence belongs to the connection's one prober, which lives in the
// helper's supervisor, and its default is that policy's (15 s). A profile that
// names no interval leaves ConnectConfig.KeepaliveInterval zero — "no
// opinion" — and the prober answers with its own default; substituting a
// number here would be a second default, and the helper cannot tell a
// substituted one from a person's.

// buildConfig constructs a ConnectConfig from a profile, handling credential
// resolution, effective profile inheritance, and jump host recursion.
func (r *Resolver) buildConfig(prof *profile.SSHProfile, visited map[string]bool) (*ssh.ConnectConfig, error) {
	if r.open == nil {
		return r.buildConfigForHost(prof, visited, nil, nil)
	}
	eff, err := r.effective(*prof)
	if err != nil {
		return nil, err
	}
	oracle, err := r.oracleConfig(r.open.ctx, profileDestination(eff, prof.Options.Host), presentedIdentity(eff.ResolvedOptions))
	if err != nil {
		return nil, err
	}
	cfg, err := r.buildConfigForHost(prof, visited, oracle.config, nil)
	if cfg != nil {
		cfg.HostConfigSnapshot = oracle.config
	}
	return cfg, err
}

// buildConfigForHost is buildConfig with the destination's canonical hostname
// and route already decided by the caller.
//
// hc is the unified resolver's oracle answer. Nil preserves the legacy
// profile resolution used by callers outside pane opens. A nil jumpProfileID
// leaves the saved route in charge. An explicit empty override is a direct route.
func (r *Resolver) buildConfigForHost(prof *profile.SSHProfile, visited map[string]bool, hc *ssh.HostConfig, jumpProfileID *string) (*ssh.ConnectConfig, error) {
	cfg := &ssh.ConnectConfig{}

	// Resolve effective profile (profile + group inheritance + defaults).
	groups, err := r.loadGroups()
	if err != nil {
		return nil, fmt.Errorf("load groups: %w", err)
	}
	// No global defaults store yet — pass empty.
	eff, err := profile.ResolveEffectiveProfile(*prof, groups, profile.SparseSSHOptions{})
	if err != nil {
		return nil, fmt.Errorf("resolve effective profile for %s: %w", prof.ID, err)
	}

	// Use the effective profile's port (profile > group chain > global > 22).
	// ~/.ssh/config Port is applied at connect time by resolveConfig, which
	// is outranked by the explicit cfg.Port set here.
	cfg.Port = eff.ResolvedOptions.Port

	// Copy keepalive/timeout/agentforward from effective profile.
	// The profile stores MILLISECONDS; ConnectConfig fields are time.Duration.
	// Keepalive is what notices a transport that died without saying so —
	// the NAT or firewall that drops packets and sends no RST. Nothing else
	// in the stack can: a write into that connection simply never returns,
	// and the session's write queue can only report that it is stuck, not
	// end it. So a profile that names no interval still gets probed: ZERO
	// here means "no opinion", and the connection manager's own default
	// applies (nocx-o2le's promise, now kept by the party that holds the
	// prober — design §5.3, "a zero never means do not probe").
	if eff.ResolvedOptions.KeepaliveInterval > 0 {
		cfg.KeepaliveInterval = time.Duration(eff.ResolvedOptions.KeepaliveInterval) * time.Millisecond
	}
	if eff.ResolvedOptions.ReadyTimeout > 0 {
		cfg.ReadyTimeout = time.Duration(eff.ResolvedOptions.ReadyTimeout) * time.Millisecond
	}
	cfg.AgentForward = eff.ResolvedOptions.AgentForward

	// A saved connection publishes the integration bundle over SFTP in
	// every integrating mode. The installer is attached here, on the profile path,
	// so the publish happens only when nocx owns the transport.
	cfg.RemoteInstaller = r.remoteInstaller

	// Identity comes from the profile itself (ADR-0017): User and Auth are
	// always inline, and the secret bindings are the references the profile
	// authenticates with.
	o := eff.ResolvedOptions
	cfg.User = o.User
	if hc != nil {
		dest := effectiveDestination(profileDestination(eff, prof.Options.Host), hc)
		cfg.User, cfg.Port = dest.User, dest.Port
	}
	// The dial's credential facts come from ONE mapping (resolve.go's
	// dialCredential), the one the refusal table also reads: what this dial
	// authenticates with and whether an OpenSSH authentication directive decides
	// its carrier are the same question, asked before the dial and during it.
	identity := dialCredential(o)
	cfg.AuthMode = identity.Mode
	cfg.KeyFile = identity.KeyFile

	// Authorized endpoint: the profile's Host is resolved through
	// ~/.ssh/config to get the canonical hostname (not the alias), then
	// stored as the authorization identity. At connect time, the same
	// resolution is applied to the dial target, so an alias connects and
	// a HostName change (drift) is detected as a mismatch.
	var authHost string
	if hc != nil {
		authHost = hc.HostName
	} else {
		var err error
		authHost, err = r.resolveProfileHost(prof.Options.Host)
		if err != nil {
			return nil, err
		}
	}
	cfg.AuthorizedEndpoint = authHost
	if cfg.Port > 0 {
		cfg.AuthorizedEndpoint = net.JoinHostPort(authHost, strconv.Itoa(cfg.Port))
	}

	// Wire the stanced resolver for late-bound password/passphrase/key reads.

	// The connection-password ask (the prompt rung): wired whenever the
	// transport ask is available, so the auth ladder for a password-capable
	// profile never ends empty (tabby's model). ConnectionName is the
	// profile's display name — the prompt names the connection it is asking
	// about (nocx-s8jn). AskerFor pins the profile id the remember path
	// must update.
	cfg.ConnectionName = prof.Name
	// ProfileID travels beside it for the same reason (nocx-y6fh7 item 4,
	// round 3): a helper-hosted dial's own interactive rung echoes both
	// back on its password ask, and every destination-resolving caller in
	// internal/ssh reaches the wire through the SAME resolveDialEndpoint —
	// one owner of "which connection and profile is this", not a second
	// stamping added at whichever call site happens to build the spawn.
	cfg.ProfileID = prof.ID
	if r.asker != nil {
		cfg.PasswordRequester = r.AskerFor(prof.ID)
	}
	if usesVaultCredential(o) {
		cfg.Secrets = r.secrets
	}
	if identity.KeySecretID != "" {
		cfg.KeySecretID = identity.KeySecretID
	}
	if identity.PasswordSecretID != "" {
		cfg.SecretID = identity.PasswordSecretID
	}
	if o.KeyPassphraseSecret != "" {
		cfg.PassphraseSecretID = credential.SecretID(o.KeyPassphraseSecret)
	}

	// Transitional principal for session revocation: sessions are matched by
	// the auth material they were opened with. With the credential aggregate
	// gone this is the bound secret itself (ADR-0017); the field is renamed
	// in the same sweep that deletes the aggregate.
	principal := o.PasswordSecret
	if principal == "" {
		principal = o.KeySecret
	}
	cfg.CredentialID = principal

	// Resolve jump host if set (from effective profile, which may inherit it).
	jumpHostID := eff.ResolvedOptions.JumpHost
	if jumpProfileID != nil {
		jumpHostID = *jumpProfileID
	}
	if jumpHostID != "" {
		if err := r.attachJumpRoute(cfg, jumpHostID, visited, prof.ID); err != nil {
			return nil, err
		}
	}

	return cfg, nil
}

// attachJumpRoute points cfg at the given saved connection as its jump host:
// the flat fields a single-hop reader uses, and JumpConfig carrying the whole
// recursive chain so whoever resolves a route follows it without a second
// reading of the flat fields.
//
// It is one function because two doors reach it — a profile whose own options
// name a jump host, and a destination whose configuration's ProxyJump resolved
// to one — and a hop's route fields must be derived the same way whichever
// door was used.
func (r *Resolver) attachJumpRoute(cfg *ssh.ConnectConfig, jumpHostID string, visited map[string]bool, from string) error {
	if visited[jumpHostID] {
		return fmt.Errorf("cyclic jump host reference: %s -> %s", from, jumpHostID)
	}
	visited[jumpHostID] = true

	jumpProf, err := r.findProfile(jumpHostID)
	if err != nil {
		return fmt.Errorf("jump host %s: %w", jumpHostID, err)
	}

	jumpCfg, err := r.buildConfig(&jumpProf, visited)
	if err != nil {
		return fmt.Errorf("jump host %s: %w", jumpHostID, err)
	}

	cfg.JumpHost = jumpProf.Options.Host
	cfg.JumpPort = jumpCfg.Port
	cfg.JumpUser = jumpCfg.User
	cfg.JumpKeyFile = jumpCfg.KeyFile
	cfg.JumpAuthMode = jumpCfg.AuthMode
	cfg.JumpConfig = jumpCfg

	if jumpCfg.Secrets != nil {
		cfg.JumpSecrets = jumpCfg.Secrets
		cfg.JumpSecretID = jumpCfg.SecretID
		cfg.JumpPassphraseSecretID = jumpCfg.PassphraseSecretID
		cfg.JumpAuthorizedEndpoint = jumpCfg.AuthorizedEndpoint
	}

	return nil
}

// resolveProfileHost applies the ConfigResolver's HostName resolution to a
// profile's host, returning the canonical hostname. When no resolver is
// configured, the original host is returned unchanged (no resolution).
// Uses context.Background() since profile resolution runs during
// configuration, not on the connect path; the resolver's own 10s internal
// timeout still bounds the subprocess.
func (r *Resolver) resolveProfileHost(host string) (string, error) {
	if ssh.IsOptionLikeHost(host) {
		return "", fmt.Errorf("profile host must not begin with a dash")
	}
	if r.configResolver == nil {
		return host, nil
	}
	resolved, err := r.configResolver.ResolveHost(context.Background(), host)
	if err != nil || resolved == "" {
		return host, nil
	}
	return resolved, nil
}

// ErrProfileNotFound is returned when a profile ID is not found.
var ErrProfileNotFound = errors.New("not found")
