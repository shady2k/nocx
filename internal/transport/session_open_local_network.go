package transport

const localNetworkUnreachableCode = -32016

type localNetworkRefusalData struct {
	Reason string `json:"reason"`
}

// RefuseLocalNetworkUnreachable carries the helper's dial outcome to the
// renderer. An unreachable LAN host and a privacy refusal can look alike.
func RefuseLocalNetworkUnreachable() error {
	return &openRefusal{
		code:    localNetworkUnreachableCode,
		message: "Could not reach the host on the local network. Check that it is online and that nocx has access in System Settings > Privacy & Security > Local Network.",
		data:    localNetworkRefusalData{Reason: "local-network-unreachable"},
	}
}
