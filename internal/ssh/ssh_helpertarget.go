package ssh

// The destination a HELPER needs, resolved by the coordinator.
//
// # Why the coordinator resolves it and the helper only dials
//
// The owner's invariant (plan §1-§3) is that every ssh connection is made by
// the local helper and the coordinator holds no ssh client. That moves the
// DIAL, and it cannot move the two things a dial needs decided:
//
//   - which host, port and account this is. An alias is resolved through
//     ~/.ssh/config, and the party that reads that file is the coordinator.
//   - what to authenticate with, and whether this credential is authorized
//     for that endpoint at all. A credential is bound to an endpoint by the
//     profile that names it, and an authorization check the helper could run
//     would be a check the helper could also skip — the same-UID boundary
//     (D12) means it has no way to know it was asked to.
//
// So ResolveTarget answers exactly the facts a helper needs and nothing it
// could act on by itself: an address, an account, and a REFERENCE to the
// credential — never the material. The material crosses only when the helper
// asks for it at the moment it has to present it (proto's reverse ops), which
// is what keeps a helper holding no secret at rest.
//
// # What each credential resolves to, and why the wire can carry all of them
//
// A stored key, a key FILE this process reads and an ssh-agent key all resolve
// to the same wire shape — a reference plus the public half — because the only
// thing a handshake needs from a key is a SIGNATURE, and a signature is exactly
// what a reference lets the helper ask for. Which of the three a reference
// names is the coordinator's business alone (ssh_helpercred.go), and an
// encrypted key is unlocked HERE, where its passphrase lives, so nothing a
// helper holds is ever a key.
//
// The prompt rung is the one that resolves to no reference at all: a person is
// the credential, and the helper asks for them the way it asks for anything
// else (proto.OpPrompt). It resolves only when the connection carries a
// password requester, which is the boundary a PROBE crosses — a probe answers a
// question the product asked itself and may not stop to ask a person.
//
// # The route
//
// A destination reached through jump hosts resolves to a flat, ordered list of
// hops (DialEndpoint, the same shape as the target itself): each hop is dialed
// from the one before it, each has its own account and credential, and each
// one's host key is verified by the coordinator — the helper has no
// known_hosts to verify anything against. What a hop's key is STORED under is
// the coordinator's own derivation and travels with the hop
// (KnownHostsAddr), because a target reached through one bastion is a different
// machine as far as the key store is concerned from the same target dialed
// directly.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/helper/proto"
	gossh "golang.org/x/crypto/ssh"
)

// DialAuthKind is how a resolved target authenticates, in the closed set the
// helper's wire carries (proto.SSHAuthKind, spelled the same and held to it by
// the coordinator's own mapping).
type DialAuthKind string

const (
	// DialAuthPassword presents a stored password.
	DialAuthPassword DialAuthKind = "password"
	// DialAuthKey proves possession of a private key by signing: the stored
	// key of a linked credential, an inline key file, or a key the ssh-agent
	// holds. The three are one kind on this wire because they are one METHOD —
	// what differs is which coordinator-side resolver answers `sign`.
	DialAuthKey DialAuthKind = "key"
	// DialAuthInteractive answers the server's own keyboard-interactive
	// prompts from the coordinator's UI. It carries no credential: the person
	// is the credential, and the reference a person would have would name
	// nothing (see the file header).
	DialAuthInteractive DialAuthKind = "interactive"
)

// DialKey is ONE private key this endpoint may offer, and the credential that
// signs with it.
//
// It is the pair and not two parallel lists, because the two halves are one
// fact: x/crypto/ssh asks a Signer for PublicKey() BEFORE it asks for a
// signature, so a key is "the public half the far side is shown, and the
// reference this process signs with when it is challenged" — and a list of
// keys whose order did not travel with their references would be two things to
// keep in step across the wire.
type DialKey struct {
	// Credential names where the private half lives: a vault secret, a file
	// this process reads, an agent key by fingerprint. Opaque to the helper.
	Credential CredentialRef
	// Passphrase names the passphrase of an encrypted key, when the profile
	// bound one. Empty for an unencrypted key and for an agent key, which this
	// process never parses.
	Passphrase CredentialRef
	// PublicKey is the wire-format public half (RFC 4253 §6.6).
	PublicKey []byte
}

// DialEndpoint is one resolved ssh endpoint: the address, the account, what to
// present there, and the address its host key is stored under. It is a
// destination and a hop at once, because they are the same three facts and a
// hop is a destination that is not routed any further.
type DialEndpoint struct {
	Host string
	Port int
	User string
	Auth DialAuthKind
	// Credential names the material a PASSWORD presents. It is the
	// COORDINATOR's reference and is opaque to the helper, which echoes it back
	// when it asks for what it names. Empty for DialAuthKey, whose material is
	// in Keys, and for DialAuthInteractive, which names no material at all.
	Credential CredentialRef
	// Keys are the private keys this endpoint offers, IN ORDER — one for a
	// credential the profile named, and several for the discovery and
	// agent cases, where OpenSSH itself offers a queue of keys and lets the
	// server answer the first one it accepts.
	//
	// It is a list rather than a single key because one key per dial is a
	// refusal for two ordinary setups: an agent holding several keys, and a
	// home directory with more than one default key in it. Both are the
	// handshake's own shape — `publickey` is a query per key, and the far side
	// answers each in turn — so what travels is the queue, and NOT a second
	// attempt after a failed authentication, which is what MaxAuthTries exists
	// to bound.
	Keys []DialKey
	// PromptAfterKeys offers the interactive rung AFTER the queue in Keys
	// is rejected. It exists for the discovery arm — a connection that
	// named no credential and no mode, the ordinary "connect with my
	// keys" — whose server wants a password: ssh itself answers that with
	// a prompt after the keys fail, and a helper dial carrying keys only
	// ended instead with "no supported methods remain" and no way to ask
	// (nocx-1ebrs.44). The rung carried is the SAME one a DialAuthInteractive
	// dial carries — the coordinator's own connection-password ask, nothing
	// stored repeated under a second name — so this is the ladder's last
	// rung following the keys, not a stored secret sprayed after them.
	//
	// Set only for auto mode with a wired requester: an explicit publicKey
	// connection means keys, and a probe takes the requester off. False
	// leaves the dial exactly as it was.
	PromptAfterKeys bool
	// KnownHostsAddr is the address this endpoint's host key is stored under,
	// which is the dial address for a direct route and a route-derived digest
	// for a host reached through a jump (see knownHostsTargetAddr). It is
	// resolved HERE because known_hosts is this process's file and the digest
	// is this package's rule: a helper that re-derived either would be a second
	// answer to "which machine is this".
	KnownHostsAddr string
	// HostKeyAlgorithms is the coordinator's trusted-key preference, or nil for defaults.
	HostKeyAlgorithms []string
	// ConnectionName and ProfileID name the saved connection this endpoint
	// was resolved from — the coordinator's own values, carried through so
	// a helper-hosted dial's interactive rung can echo them back on a
	// password ask (nocx-y6fh7 item 4, round 3), whichever of this
	// package's several destination-resolving callers (a pane's own spawn,
	// the shell-integration publish, a probe lease, a proxied channel) built
	// this endpoint — ONE resolution, here, rather than a second stamping
	// at each call site. Both empty for a hop: a jump host is not a saved
	// connection a person's remember checkbox could bind to, and for a
	// direct-host open, which names no profile at all.
	ConnectionName string
	ProfileID      string
}

// DialTarget is everything a helper needs to open a connection, and nothing it
// may decide for itself: the destination, and the hops it is reached through in
// dial order.
type DialTarget struct {
	DialEndpoint
	// Route is the intermediate hosts, in dial order: Route[0] is dialed from
	// this machine, each next hop through the one before it, and the
	// destination through the last. Empty for a direct connection.
	Route []DialEndpoint
}

// ResolveTarget resolves a host and its connect options into the destination a
// helper dials.
//
// The authorization check runs HERE and not there, which is the one thing this
// function does that the helper could not: a linked credential may only be
// spent on the endpoint its profile identifies, and the coordinator is the
// party holding that binding.
func (rc *RealClient) ResolveTarget(ctx context.Context, host string, opts ...ConnectOption) (DialTarget, error) {
	cfg := &ConnectConfig{}
	for _, o := range opts {
		o(cfg)
	}
	return rc.resolveTarget(ctx, host, cfg, nil)
}

// ResolveTargetFromConfig builds the helper target from this open's oracle
// answer. Endpoint authorization still runs against the same dial address.
func (rc *RealClient) ResolveTargetFromConfig(ctx context.Context, alias string, cfg *ConnectConfig, snapshot *HostConfig) (DialTarget, error) {
	return rc.resolveTarget(ctx, alias, cfg, snapshot)
}

func (rc *RealClient) resolveTarget(ctx context.Context, host string, cfg *ConnectConfig, snapshot *HostConfig) (DialTarget, error) {
	endpoint, err := rc.resolveDialEndpoint(ctx, host, cfg, cfg.AuthorizedEndpoint, cfg.SecretID, false, snapshot)
	if err != nil {
		return DialTarget{}, err
	}
	route, err := rc.resolveRoute(ctx, cfg, snapshot != nil)
	if err != nil {
		return DialTarget{}, err
	}
	return DialTarget{DialEndpoint: endpoint, Route: route}, nil
}

// WithoutInteractiveDialTarget takes the person out of an already-resolved
// target, for a PROBE that runs inside an open that was resolved for somebody.
//
// It is the counterpart of WithoutPasswordPrompt for a target that has already
// been resolved: an open asks ~/.ssh/config once (nocx-u0yy1), so a probe
// running inside that open inherits the target the person's open resolved —
// and a target resolved with a requester can carry the interactive rung or
// PromptAfterKeys. A probe may not stop and ask a person (nocx-bzac4), so this
// returns a COPY with the prompt after the key queue turned off, and refuses
// the target by name when the interactive rung is the only method it has,
// exactly as resolution does with the requester un-wired (ErrNoAuthMethod).
//
// The original is untouched: the same target is the pane's own destination and
// must keep the rung its open resolved. Keys and the route travel unchanged,
// and PromptAfterKeys is not part of the connection identity, so the helper's
// pool key is the same entry the interactive leg will use.
func WithoutInteractiveDialTarget(target DialTarget) (DialTarget, error) {
	stripped := target
	if len(target.Route) > 0 {
		stripped.Route = make([]DialEndpoint, len(target.Route))
		copy(stripped.Route, target.Route)
	}
	if err := stripInteractiveRung(&stripped.DialEndpoint); err != nil {
		return DialTarget{}, err
	}
	for i := range stripped.Route {
		if err := stripInteractiveRung(&stripped.Route[i]); err != nil {
			return DialTarget{}, err
		}
	}
	return stripped, nil
}

// stripInteractiveRung removes the person from one endpoint, or refuses the
// endpoint when the person is all it has.
func stripInteractiveRung(endpoint *DialEndpoint) error {
	endpoint.PromptAfterKeys = false
	if endpoint.Auth == DialAuthInteractive {
		return &ErrNoAuthMethod{User: endpoint.User, Host: endpoint.Host, Mode: string(DialAuthInteractive)}
	}
	return nil
}

// resolveDialEndpoint resolves ONE endpoint: its address and account through
// ~/.ssh/config, its credential's authorization against that address, and the
// credential itself as a reference plus whatever public half the helper needs to
// ask for signatures.
//
// authorizedEndpoint and secretID are the parent hop's binding when this is a
// hop: a jump host's credential is bound by the profile that names it, and the
// flat Jump* fields carry that binding for the one-hop case.
func (rc *RealClient) resolveDialEndpoint(
	ctx context.Context, host string, cfg *ConnectConfig,
	authorizedEndpoint string, secretID credential.SecretID, jump bool, snapshot *HostConfig,
) (DialEndpoint, error) {
	var resolved *resolvedConfig
	if snapshot != nil {
		resolved = mergeHostConfig(host, cfg, snapshot)
	} else {
		var err error
		resolved, err = rc.resolveConfig(ctx, host, cfg)
		if err != nil {
			return DialEndpoint{}, fmt.Errorf("resolve config for %s: %w", host, err)
		}
	}
	// The same check acquirePooled runs before its own dial, called through
	// the same function: a helper-opened connection must be bound by exactly
	// the authorization a coordinator-opened one was, and the way to guarantee
	// that is to run the check rather than to describe it.
	if cfg.Secrets != nil {
		resolvedAuthz := authorizedEndpoint
		if snapshot == nil {
			resolvedAuthz = rc.resolveAuthzEndpoint(ctx, authorizedEndpoint)
		}
		if authErr := checkAuthorization(resolvedAuthz, resolved, string(secretID), jump); authErr != nil {
			return DialEndpoint{}, authErr
		}
	}

	endpoint := DialEndpoint{
		Host: resolved.hostName,
		Port: resolved.port,
		User: resolved.user,
		// Read off cfg directly rather than a caller's claim: this IS the
		// connection.Resolver's own value when cfg is a profile's config
		// (buildConfig sets both), and the zero value for a hop built with
		// no such option (jumpConnectConfig's flat fallback) or a
		// direct-host open — both real states, not gaps (nocx-y6fh7 item 4,
		// round 3).
		ConnectionName: cfg.ConnectionName,
		ProfileID:      cfg.ProfileID,
	}
	if err := rc.resolveCredential(ctx, resolved, cfg, &endpoint); err != nil {
		return DialEndpoint{}, err
	}
	// The storage identity is this package's own derivation, over the same
	// inputs every dial here uses (knownHostsTargetAddr), so the key a helper's
	// handshake is checked against is the key this process's own trust
	// decision (CheckHostKey) was made against.
	endpoint.KnownHostsAddr = knownHostsTargetAddr(
		net.JoinHostPort(resolved.hostName, strconv.Itoa(resolved.port)), cfg)
	endpoint.HostKeyAlgorithms = rc.knownHostKeyAlgorithms(endpoint.KnownHostsAddr)
	return endpoint, nil
}

// credentialArm is which rung of the stored-credential ladder a dial takes.
//
// The ladder is a closed table read in ONE order, and two questions are asked
// of it: the dial asks which credential to build, and the transport decision
// asks whether this connection signs with a credential its profile owns —
// because only then is an OpenSSH authentication directive a policy rather
// than a refusal (internal/connection's plainRefusal). Two copies of this order
// would disagree exactly where it matters: a profile that binds only a KEY
// PASSPHRASE and no key has a Vault reference and no credential the ladder
// uses, so it falls to key discovery — which opens the agent a configuration's
// `IdentityAgent none` forbids. One table, asked twice.
type credentialArm int

const (
	// credentialArmStoredKey: the profile's own key, held in the vault.
	credentialArmStoredKey credentialArm = iota
	// credentialArmKeyFile: the profile's own key FILE, whose passphrase may
	// also come from the vault.
	credentialArmKeyFile
	// credentialArmAgent: the running agent and nothing else.
	credentialArmAgent
	// credentialArmPassword: the profile's own stored password.
	credentialArmPassword
	// credentialArmKeyboardInteractive: the method that answers the server's
	// keyboard-interactive questions.
	credentialArmKeyboardInteractive
	// credentialArmDiscovery: OpenSSH's own key discovery, then the prompt.
	credentialArmDiscovery
	// credentialArmPrompt: password mode with nothing stored — the person is
	// asked.
	credentialArmPrompt
)

// credentialArmFor reads the ladder's order. Its inputs are the four facts a
// profile supplies, already mapped onto the dial's own fields, so the caller
// cannot ask about anything the dial would decide differently.
func credentialArmFor(mode string, keySecret credential.SecretID, keyFile string, passwordSecret credential.SecretID) credentialArm {
	passwordCapable := mode == "" || mode == "password"
	keyCapable := mode == "" || mode == "publicKey"
	switch {
	case keyCapable && keySecret != "":
		return credentialArmStoredKey
	case keyCapable && keyFile != "":
		return credentialArmKeyFile
	case mode == "agent":
		return credentialArmAgent
	case passwordSecret != "" && passwordCapable:
		return credentialArmPassword
	case mode == "keyboardInteractive":
		return credentialArmKeyboardInteractive
	case keyCapable:
		return credentialArmDiscovery
	}
	return credentialArmPrompt
}

// DialCredential is a profile's chosen authentication method and bound secrets
// in the four facts the ladder is decided from. It exists so the transport
// decision and the dial read the SAME order: internal/connection builds it from
// the profile it is about to dial, and OwnsIdentity answers the one question
// that decision needs.
type DialCredential struct {
	Mode             string
	KeySecretID      credential.SecretID
	KeyFile          string
	PasswordSecretID credential.SecretID
}

// OwnsIdentity reports whether a dial with these facts signs with a credential
// the profile itself holds — a stored key, a key file, a stored password, or an
// answer from the person — before it can reach the agent or key discovery.
//
// Only then does an OpenSSH authentication directive describe how the
// machine's ssh would sign rather than what this dial must do: a connection
// whose ladder ends in the agent or in discovery DOES consult those, and a
// configuration that refuses an agent still decides its carrier.
func (d DialCredential) OwnsIdentity() bool {
	switch credentialArmFor(d.Mode, d.KeySecretID, d.KeyFile, d.PasswordSecretID) {
	case credentialArmAgent, credentialArmDiscovery:
		return false
	}
	return true
}

// UsesVaultSecret reports whether the arm this dial takes signs with material
// that only this process can read: a key held in the Vault, or a password held
// there. It is the question the system's ssh refuses on — that carrier can be
// handed a key FILE and can ask the person, but nothing a Vault holds.
//
// A secret the profile kept from an earlier method is not this credential: the
// ladder never reaches it, so it neither decides the carrier nor can it be
// refused on. The arm decides, exactly as it does for OwnsIdentity.
func (d DialCredential) UsesVaultSecret() bool {
	switch credentialArmFor(d.Mode, d.KeySecretID, d.KeyFile, d.PasswordSecretID) {
	case credentialArmStoredKey, credentialArmPassword:
		return true
	}
	return false
}

// Describe names, in words a person reads, the credential this dial presents
// and what to check about it. It exists for the sentence a refused sign-in
// carries: "the server rejected the sign-in" says nothing about WHAT was
// offered, and the right key refused and the wrong key offered are two
// different defects with one symptom (ALX-3630: a Vault secret holding a key
// the host authorises for another account). A caller that names the credential
// turns that sentence into something a person can act on.
//
// The two halves are one switch rather than two, because they are one
// statement about the same arm: what it is, and what a person does next.
//
// It describes the ARM, never the material: no fingerprint, no path, no name.
func (d DialCredential) Describe() (credential, check string) {
	switch credentialArmFor(d.Mode, d.KeySecretID, d.KeyFile, d.PasswordSecretID) {
	case credentialArmStoredKey:
		return "the key stored in the Vault", "that the host authorises it for this account"
	case credentialArmKeyFile:
		return "the key file this connection names", "that the host authorises it for this account"
	case credentialArmAgent:
		return "the key in your SSH agent", "that the host authorises it for this account"
	case credentialArmPassword:
		return "the password stored in the Vault", "the password and the account"
	case credentialArmKeyboardInteractive:
		return "the answers to the server's sign-in questions", "the answers and the account"
	case credentialArmDiscovery:
		// Discovery ends by asking, when somebody can be asked: naming only the
		// keys would describe half of what was offered.
		return "the keys OpenSSH finds on this machine, and the password nocx asks for",
			"the password, the account, and which keys the host accepts"
	}
	return "the password nocx asks for", "the password and the account"
}

// NeedsPerson reports whether the arm this dial takes can still need somebody
// at the screen: the prompt rung, the server's own questions, or a discovery
// that ends by asking. It exists for the one caller that dials WITHOUT a person
// — the selection probe an open runs first — and must not read that dial's
// refusal as the last word: the pane's own dial can ask where the probe could
// not. A credential the profile fully holds (a stored key, a stored password, a
// key file) signs without anybody, and its refusal is final (ALX-3630).
func (d DialCredential) NeedsPerson() bool {
	switch credentialArmFor(d.Mode, d.KeySecretID, d.KeyFile, d.PasswordSecretID) {
	case credentialArmKeyboardInteractive, credentialArmDiscovery, credentialArmPrompt:
		return true
	}
	return false
}

// resolveCredential fills in WHAT this endpoint authenticates with.
//
// # The order, and why it is the profile's before the ladder's
//
// The coordinator's own auth chain tries several rungs in a fixed order, and
// this wire carries ONE METHOD per dial for a STORED secret — deliberately,
// because repeating one against one host is indistinguishable from password
// spraying and MaxAuthTries is finite. So the ladder has to be collapsed, and
// the rule for collapsing it is: what the PROFILE declared wins, and the
// chain's own order decides only among things nobody declared.
//
// The interactive rung is the one exception, and it is not the same rule
// relaxed: nothing stored is repeated under a second name there, because
// nothing is stored. `DialAuthInteractive` offers the server BOTH
// password-shaped methods (`password` and `keyboard-interactive`) precisely
// because it carries no material of its own to pick one in advance — each is
// the SAME live person answering the SAME question through the coordinator's
// one ask (sshsvc.interactiveMethods), so a server that speaks either is answered
// once, not sprayed twice.
//
// That is what keeps a connection whose profile binds a stored password from
// silently being dialed with an agent key that happens to be loaded on this
// machine — and it is also why DEFAULT KEY DISCOVERY is the arm for "the
// profile named nothing", not an arm that outranks a stored password. Those
// paths are the ladder's last-resort discovery rather than a credential a
// profile names; putting them above the password rung would re-key every
// connection whose profile binds a password to whichever default key happens to
// sit in the person's home, which is a change nobody asked for.
//
// # What the discovery arm does, and why it is not optional
//
// A profile that names NOTHING is the ordinary local setup — "connect to this
// host with my keys" — and OpenSSH answers it by offering every key it finds:
// the agent's, and the identity files its configuration lists, which is ssh's
// own default list when the configuration lists none. Without this arm such a
// profile is REFUSED by name through the helper, which is the ordinary setup
// turned into a failure. The order, the deduplication and the fall-through past
// a locked key are discoveredKeys' own subject.
//
// One method, several KEYS: the queue above is a list of public keys inside a
// single `publickey` method, and each is a query the far side answers in turn.
// That is not a second attempt at authentication, it is what the method is —
// the same shape the agent rung has always had on the coordinator's own path.
func (rc *RealClient) resolveCredential(ctx context.Context, resolved *resolvedConfig, cfg *ConnectConfig, endpoint *DialEndpoint) error {
	mode := cfg.AuthMode
	passwordCapable := mode == "" || mode == "password"

	switch credentialArmFor(mode, cfg.KeySecretID, cfg.KeyFile, cfg.SecretID) {
	case credentialArmStoredKey:
		// The signer is built here for its PUBLIC half only — the private
		// half never leaves the call, and the read is stanced so a sealed
		// vault raises the unlock a person answers (ADR-0032) rather than
		// being reported as an unusable credential.
		signer, err := rc.storedKeySigner(ctx, cfg)
		if err != nil {
			return err
		}
		endpoint.Auth = DialAuthKey
		endpoint.Keys = []DialKey{{
			Credential: VaultRef(cfg.KeySecretID),
			Passphrase: passphraseRef(cfg.PassphraseSecretID),
			PublicKey:  signer.PublicKey().Marshal(),
		}}
		return nil

	case credentialArmKeyFile:
		// An inline key FILE: what the profile named. The bytes are read and
		// parsed HERE — parse and sign, never hand over — and the passphrase,
		// when the profile binds one, is read from the same store it has always
		// been read from. A key this process cannot unlock is ErrEncryptedKey,
		// which the probe reports as `needs-interactive`: the key is fine, it
		// is only locked.
		signer, err := rc.loadKey(ctx, cfg.KeyFile, cfg)
		if err != nil {
			return err
		}
		endpoint.Auth = DialAuthKey
		endpoint.Keys = []DialKey{{
			Credential: FileRef(cfg.KeyFile),
			Passphrase: passphraseRef(cfg.PassphraseSecretID),
			PublicKey:  signer.PublicKey().Marshal(),
		}}
		return nil

	case credentialArmAgent:
		return rc.resolveAgentCredential(resolved, endpoint)

	case credentialArmPassword:
		// "" is the auto ladder, which offers the stored password as a
		// PASSWORD method. The keyboard-interactive bucket is NOT folded in
		// here even though it presents the same secret: it is a different ssh
		// method, and sending a password instead would be this process
		// overriding a mode the user chose.
		endpoint.Auth = DialAuthPassword
		endpoint.Credential = VaultRef(cfg.SecretID)
		return nil

	case credentialArmKeyboardInteractive:
		return rc.resolveInteractiveCredential(resolved, cfg, endpoint)

	case credentialArmDiscovery:
		// NOTHING declared, and the mode permits a key: OpenSSH's own
		// discovery, in OpenSSH's own order.
		if keys := rc.discoveredKeys(ctx, resolved, cfg); len(keys) > 0 {
			endpoint.Auth = DialAuthKey
			endpoint.Keys = keys
			// The prompt rung FOLLOWS the keys on a connection in auto mode
			// that can ask a person (nocx-1ebrs.44): ssh itself answers a
			// server that rejects every discovered key with a password
			// prompt, and a dial that stopped at the keys ended instead in
			// "no supported methods remain" — an unsaved host whose server
			// wants a password was unreachable from the connect UI. An
			// explicit publicKey connection means keys, so nothing follows
			// them, and a probe (requester off) is never asked anything.
			if mode == "" && cfg.PasswordRequester != nil {
				endpoint.PromptAfterKeys = true
			}
			return nil
		}
		// Nothing was found to offer, and that is a state with two different
		// endings rather than one: a connection that can ask a PERSON still has
		// the ladder's last rung, and one that cannot — a probe, which takes
		// the requester off — is refused below by name. "No default key is
		// present" therefore reads as the refusal it is, and never as a dial
		// with no method.
		if passwordCapable && cfg.PasswordRequester != nil {
			endpoint.Auth = DialAuthInteractive
			return nil
		}

	case credentialArmPrompt:
		// The prompt rung — the ladder's last password-capable rung, and the
		// one a person answers. Wired only when the connection carries a
		// requester: a probe takes that wiring off (ssh.WithoutPasswordPrompt),
		// so a probe of such a profile declines here instead of raising a
		// dialog nobody asked for.
		if cfg.PasswordRequester != nil {
			endpoint.Auth = DialAuthInteractive
			return nil
		}
	}

	// Everything else: a mode that filters out what the profile has, or a
	// connection with nothing declared and nothing to fall back to. The
	// sentence names the mode, because the fix is a profile edit and not a
	// host to go and look at.
	return &ErrNoAuthMethod{User: resolved.user, Host: resolved.hostName, Mode: mode}
}

// passphraseRef names a passphrase only when the profile bound one: an empty
// secret id is the zero reference, which is how "this key has no passphrase"
// crosses.
func passphraseRef(id credential.SecretID) CredentialRef {
	if id == "" {
		return CredentialRef{}
	}
	return VaultRef(id)
}

// resolveAgentCredential offers EVERY key the running ssh-agent holds, in the
// agent's own order.
//
// # Why the whole set and not the first one
//
// An agent is where a person's keys are: several of them, for several hosts,
// and the one a given host accepts is frequently not the one the agent lists
// first. Offering one was a refusal for that setup — and a refusal that reads
// as "the host rejected your credential", which sends somebody to look at a
// host that is fine.
//
// The list is the handshake's own shape rather than a second attempt: ssh's
// `publickey` method is a QUERY per key ("would you accept this one?") and the
// server answers each in turn, which is what `ssh` itself does with an agent
// holding several keys. `gossh.PublicKeys(signers...)` is that method, so the
// order the agent reports is the order the far side sees, and the first key it
// accepts is the one that signs.
//
// The failure is ErrNoAuthMethod with Mode "agent", which is the type the app's
// own ladder has answered with since it had this rung: an agent is a fact about
// the person's desktop session, and the sentence says so.
func (rc *RealClient) resolveAgentCredential(resolved *resolvedConfig, endpoint *DialEndpoint) error {
	keys, err := rc.agentKeys()
	if err != nil {
		rc.log.Debug("no agent key to offer", "host", resolved.hostName, "error", err)
		return &ErrNoAuthMethod{User: resolved.user, Host: resolved.hostName, Mode: "agent"}
	}
	endpoint.Auth = DialAuthKey
	endpoint.Keys = agentDialKeys(keys)
	return nil
}

// agentDialKeys renders agent public keys into what the wire carries: a
// fingerprint reference and the public half, one pair per key, in order.
func agentDialKeys(keys []gossh.PublicKey) []DialKey {
	out := make([]DialKey, 0, len(keys))
	for _, key := range keys {
		out = append(out, DialKey{
			Credential: AgentRef(gossh.FingerprintSHA256(key)),
			PublicKey:  key.Marshal(),
		})
	}
	return out
}

// discoveredKeys is OpenSSH's own key discovery, for a connection whose profile
// names no credential at all: the keys the agent holds, and the identity files
// the resolved configuration lists.
//
// # Where the list comes from, and why not from here
//
// The identity files are the resolver's answer — every `identityfile` line of
// ssh -G's output, in its order, which is OpenSSH's own default list when the
// configuration names none. They are read through the ONE resolver this
// package already has (ADR-0015) rather than from a list kept here: the
// hard-coded `id_ed25519, id_rsa, id_ecdsa` that used to sit beside it was a
// second answer to "which keys does this machine offer", and it disagreed with
// ssh on the order, on the key types ssh 10 knows (id_ecdsa_sk, id_mldsa44…)
// and on every config that names its own files.
//
// # The order
//
// OpenSSH's own queue (`pubkey_prepare`) is: certificates, the identity files
// the agent also holds, the agent's other keys, PKCS#11 keys, and last the
// identity files read from disk. Two of those arms do not exist here — this
// package handles no certificate files and no PKCS#11 provider — and what is
// left collapses to what is built below: the AGENT's keys first, then the
// identity files, with the file whose key the agent already offered dropped.
// The collapse preserves the one thing the first two arms exist for: a key the
// agent holds is used through the agent rather than by reading the private key
// from disk, and the key is offered once.
//
// # IdentitiesOnly
//
// It suppresses the agent's keys the configuration does not name, and NOT the
// agent as a rung: a key that an `identityfile` names is still signed for by
// the agent, which is the case the directive exists to make work (a passphrase
// protected key, loaded once, while other keys on the agent stay unoffered).
// That is why the files are resolved BEFORE the agent is asked: whether a key
// the agent holds is admissible is a question about these files, and answering
// it by suppressing the agent entirely would refuse exactly that setup.
//
// An encrypted identity with a readable public half can still be offered.
// Only a server that accepts that public key can ask us to sign with it.
func (rc *RealClient) discoveredKeys(ctx context.Context, resolved *resolvedConfig, cfg *ConnectConfig) []DialKey {
	type fileKey struct {
		path string
		pub  gossh.PublicKey
	}
	var (
		files []fileKey
		named = map[string]bool{}
	)
	for _, path := range resolved.identityFiles {
		signer, err := rc.loadKey(ctx, path, cfg)
		var locked *ErrEncryptedKey
		isLocked := errors.As(err, &locked)
		var pub gossh.PublicKey
		if err == nil {
			pub = signer.PublicKey()
		} else if isLocked || resolved.identitiesOnly {
			pub = publicHalfOf(path)
		}
		if pub != nil {
			named[gossh.FingerprintSHA256(pub)] = true
		}
		if pub == nil || (err != nil && !isLocked) {
			rc.log.Debug("skipping a key file in discovery", "path", path, "error", err)
			continue
		}
		files = append(files, fileKey{path: path, pub: pub})
	}

	var keys []DialKey
	if rc.agentAvailable() {
		agentKeys, err := rc.agentKeys()
		if err != nil {
			rc.log.Debug("no agent key to offer", "host", resolved.hostName, "error", err)
		}
		for _, key := range agentKeys {
			if resolved.identitiesOnly && !named[gossh.FingerprintSHA256(key)] {
				continue
			}
			keys = append(keys, DialKey{
				Credential: AgentRef(gossh.FingerprintSHA256(key)),
				PublicKey:  key.Marshal(),
			})
		}
	}

	seen := map[string]bool{}
	for _, f := range keys {
		seen[string(f.PublicKey)] = true
	}
	for _, f := range files {
		pub := f.pub.Marshal()
		if seen[string(pub)] {
			// The agent already offered this key, and its copy signs for it.
			continue
		}
		seen[string(pub)] = true
		keys = append(keys, DialKey{
			Credential: FileRef(f.path),
			Passphrase: passphraseRef(cfg.PassphraseSecretID),
			PublicKey:  pub,
		})
	}
	return keys
}

// publicHalfOf answers the public key the `.pub` file beside a private key
// names, and nil when there is none to read.
//
// Discovery uses it to offer an encrypted file and to decide which agent
// identities IdentitiesOnly admits. OpenSSH's sshkey_load_public also checks
// the public file beside the private one.
func publicHalfOf(path string) gossh.PublicKey {
	data, err := readFileFn(path + ".pub")
	if err != nil {
		return nil
	}
	key, _, _, _, err := gossh.ParseAuthorizedKey(data)
	if err != nil {
		return nil
	}
	return key
}

// PublicFingerprintOfKeyFile answers the SHA256 fingerprint of the public key
// the `.pub` file beside a private key names, or "" when there is none.
//
// It exists for the passphrase ask (ADR-zb1e12cx): the question a person reads
// names the KEY, and a path alone would not tell two keys at one path apart.
func PublicFingerprintOfKeyFile(path string) string {
	if pub := publicHalfOf(path); pub != nil {
		return gossh.FingerprintSHA256(pub)
	}
	return ""
}

// resolveInteractiveCredential resolves the keyboard-interactive rung, which
// exists only where a person can be asked.
func (rc *RealClient) resolveInteractiveCredential(resolved *resolvedConfig, cfg *ConnectConfig, endpoint *DialEndpoint) error {
	if cfg.PasswordRequester == nil {
		// The rung is what this connection is set to, and there is nowhere to
		// raise it — a probe, or a backend with no renderer. Reported as "no
		// method" rather than as a failed authentication, because the server
		// was never asked anything.
		return &ErrNoAuthMethod{User: resolved.user, Host: resolved.hostName, Mode: cfg.AuthMode}
	}
	endpoint.Auth = DialAuthInteractive
	return nil
}

// WireDestination converts a resolved target into the destination the helper's
// wire carries: the address, the account, the credential reference, the public
// half a key needs, the storage identity each endpoint's key is verified
// under, and the route.
//
// It is the ONE conversion, and it lives here rather than in each caller
// because there are two of them (the coordinator's own helper adapters and the
// tunnel transport) and because the conversion is no longer a field-by-field
// copy: a route is a list of hops and a storage identity is a value only this
// package computes. Two copies of that would be two places for a hop to be
// dropped, and a dropped hop is a connection that dials DIRECTLY to a host the
// profile said is only reachable through a bastion — which fails as an
// unreachable host and reads as a network problem.
//
// This is the ONE place this package knows the helper's wire vocabulary, and
// the direction is deliberate: proto declares the shapes, sshsvc and the
// coordinator's adapters use them, and the alternative — every caller doing its
// own conversion — is what the paragraph above refuses.
func WireDestination(t DialTarget) proto.SSHDestination {
	d := proto.SSHDestination{
		Host:              t.Host,
		Port:              t.Port,
		User:              t.User,
		Identity:          WireIdentity(t.DialEndpoint),
		KnownHostsAddr:    t.KnownHostsAddr,
		HostKeyAlgorithms: t.HostKeyAlgorithms,
		ConnectionName:    t.ConnectionName,
		ProfileID:         t.ProfileID,
	}
	if len(t.Route) == 0 {
		return d
	}
	d.Jumps = make([]proto.SSHHop, 0, len(t.Route))
	for _, hop := range t.Route {
		d.Jumps = append(d.Jumps, proto.SSHHop{
			Host:              hop.Host,
			Port:              hop.Port,
			User:              hop.User,
			Identity:          WireIdentity(hop),
			KnownHostsAddr:    hop.KnownHostsAddr,
			HostKeyAlgorithms: hop.HostKeyAlgorithms,
		})
	}
	return d
}

// WireIdentity is the credential half of the same conversion.
//
// Each kind is spelled ONCE, in the field its kind owns: a password carries a
// credential, a key carries the ordered list of keys it offers, and the
// interactive rung — a person — carries neither, which is what makes "a
// password identity names material" and "a key identity names the keys it
// declares" rules the wire states rather than ones it merely implies.
func WireIdentity(ep DialEndpoint) proto.SSHIdentity {
	id := proto.SSHIdentity{Auth: proto.SSHAuthKind(ep.Auth)}
	switch ep.Auth {
	case DialAuthKey:
		id.Keys = make([]proto.SSHKeyOffer, 0, len(ep.Keys))
		for _, k := range ep.Keys {
			id.Keys = append(id.Keys, proto.SSHKeyOffer{
				Credential: proto.SSHCredential{
					Ref:           k.Credential.String(),
					PassphraseRef: k.Passphrase.String(),
				},
				PublicKey: k.PublicKey,
			})
		}
		// The rung that follows the keys rides with them (nocx-1ebrs.44);
		// the switch's default arm — password and interactive — carries no
		// keys, so a fallback after them has no meaning and is not set.
		id.PromptAfterKeys = ep.PromptAfterKeys
	default:
		if !ep.Credential.IsZero() {
			// A password has no second half: the passphrase belongs to a KEY,
			// and it now travels with the key it unlocks (DialKey.Passphrase).
			id.Credential = &proto.SSHCredential{Ref: ep.Credential.String()}
		}
	}
	return id
}

// jumpConnectConfig answers the ConnectConfig one hop is resolved and dialed
// with.
//
// A route reaches this package in two shapes and they mean the same thing: the
// recursive JumpConfig the connection resolver builds for a chain of profiles,
// and the flat Jump* fields a single-hop profile sets. This is the ONE place
// that reading happens — route resolution and hop resolution both go through
// it — because two readings would eventually disagree about the one hop that
// matters, and a helper would then dial a different account or a different
// credential than the coordinator resolved.
func jumpConnectConfig(parent *ConnectConfig) *ConnectConfig {
	if parent.JumpConfig != nil {
		return parent.JumpConfig
	}
	return &ConnectConfig{
		User:               parent.JumpUser,
		Port:               parent.JumpPort,
		KeyFile:            parent.JumpKeyFile,
		AuthMode:           parent.JumpAuthMode,
		Secrets:            parent.JumpSecrets,
		SecretID:           parent.JumpSecretID,
		PassphraseSecretID: parent.JumpPassphraseSecretID,
	}
}

// resolveRoute flattens the jump chain into the ordered hops a helper dials.
//
// It walks the chain in dial order, with the one reading of the two shapes a
// route can arrive in: the recursive JumpConfig the connection resolver builds,
// and the flat Jump* fields a single-hop profile sets. Each hop is resolved by resolveDialEndpoint, so a
// hop's credential goes through exactly the resolution the destination's does —
// a bastion key is read, parsed and signed for here, and never crosses.
func (rc *RealClient) resolveRoute(ctx context.Context, cfg *ConnectConfig, prepared bool) ([]DialEndpoint, error) {
	var route []DialEndpoint
	for parent := cfg; parent.JumpHost != "" || parent.JumpConfig != nil; {
		hopCfg := jumpConnectConfig(parent)
		// A hop's host is the PARENT's JumpHost, in both shapes a route
		// arrives in: the resolver sets it from the hop profile's own Host
		// (connection.buildConfig), and this walk reads it from the same field
		// with the hop's options. A chain whose parent names no host is
		// malformed, and resolving it against some other field would dial an
		// address nobody chose.
		if parent.JumpHost == "" {
			return nil, errors.New("ssh: a jump hop names no host")
		}
		// The binding the hop's credential is checked against: the hop's own
		// reference, and the parent's flat JumpSecretID only where the hop
		// names none.
		hopSecretID := hopCfg.SecretID
		if hopSecretID == "" {
			hopSecretID = parent.JumpSecretID
		}
		var snapshot *HostConfig
		if prepared {
			snapshot = hopCfg.HostConfigSnapshot
		}
		hop, err := rc.resolveDialEndpoint(ctx, parent.JumpHost, hopCfg, parent.JumpAuthorizedEndpoint, hopSecretID, true, snapshot)
		if err != nil {
			return nil, fmt.Errorf("resolve jump host %s: %w", parent.JumpHost, err)
		}
		route = append(route, hop)
		parent = hopCfg
	}
	return route, nil
}
