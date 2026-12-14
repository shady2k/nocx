package proto

const (
	ServicePanel = "panel"
	OpPanelExec  = "exec"

	MaxPanelCommand = 64 << 10
	MaxPanelStdin   = 704 << 10

	ErrCodePanelOutput     = "panel_output_truncated"
	ErrCodePanelTool       = "panel_utility_unavailable"
	ErrCodePanelSudoDenied = "panel_sudo_denied"
)

type PanelExecParams struct {
	Argv      []string           `json:"argv,omitempty"`
	Line      string             `json:"line,omitempty"`
	Stdin     []byte             `json:"stdin,omitempty"`
	Privilege PanelExecPrivilege `json:"privilege,omitempty"`
	Sudo      *PanelSudoRef      `json:"sudo,omitempty"`
}

type PanelExecPrivilege string

const (
	PanelSystemdUnit PanelExecPrivilege = "systemd-unit"
	PanelRootCrontab PanelExecPrivilege = "root-crontab"
)

type PanelExecResult struct {
	Stdout []byte `json:"stdout"`
	Stderr []byte `json:"stderr"`
	Exit   int    `json:"exit"`
}

// A stream stays live for the lifetime of its open request. TypeCancel
// cancels that request, and its response is the only terminal result.
const (
	OpPanelStreamOpen    = "stream.open"
	EventPanelStreamData = "stream.data"
	MaxPanelStreamChunk  = 32 << 10
)

type PanelStreamParams struct {
	StreamID string        `json:"streamId"`
	Kind     string        `json:"kind"`
	Source   string        `json:"source,omitempty"`
	Target   string        `json:"target,omitempty"`
	Sudo     *PanelSudoRef `json:"sudo,omitempty"`
}

type PanelStreamData struct {
	StreamID string `json:"streamId"`
	Data     []byte `json:"data"`
}

type PanelStreamEnd struct {
	StreamID string `json:"streamId"`
	Exit     int    `json:"exit"`
}
