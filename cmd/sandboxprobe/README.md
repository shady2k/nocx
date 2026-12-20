# Native sandbox development probe

This is a diagnostic for [the draft sandbox decision](https://github.com/avlokhturov/nocx/blob/2326a66ad0050d34d21dd190b6bf67cb9f7ab63c/docs/decisions/0peks186-native-sandbox-on-linux-and-macos.md).
It runs fixed commands against disposable directories. Do not use it to run
untrusted workloads. It has no connection to production tabs.

```sh
go run ./cmd/sandboxprobe
NOCX_NATIVE_PROBE=1 go test -race ./internal/sandbox ./cmd/sandboxprobe
```

Linux needs `/usr/bin/bwrap` with unprivileged user namespaces and support for
`--disable-userns`. macOS needs `/usr/bin/sandbox-exec`. Both need native Bash
with TCP redirection and working IPv4 and IPv6 loopback. First the ordinary
shell connects to a local listener, then a confined shell tries the same
connection. The probe also checks real changes to the writable fixtures and
denial of reads and writes outside them. This does not establish isolation of
all network protocols, IPC, arbitrary mounts or backend operations.

## Separate SOCKS5 connector check

```sh
go run ./cmd/sandboxprobe -socks5 "$PROXY_IP_PORT" -target "$APPROVED_IP_PORT"
```

Supply literal `IP:port` pairs (bracket IPv6). The command grants exactly the
specified TCP destination, asks the trusted proxy to connect, then closes the
connection. The proxy sees the destination. This check uses unauthenticated
SOCKS5 with no transport encryption. No name lookup or direct retry occurs.
The proxy's reply alone cannot prove the actual remote peer.

The two checks operate independently. Transparent interception, DNS forwarding,
gateway lifetime, proxy credentials and per-tab attribution remain unverified.
