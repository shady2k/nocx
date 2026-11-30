package hostconn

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
	PlainReasonSecurityKey   PlainReason = "sk-identity-file"
	PlainReasonUserRequested PlainReason = "user-requested"
)
