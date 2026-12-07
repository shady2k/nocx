package proto

const (
	// Ticket creation and revocation are session operations on the writer's
	// authenticated connection. The helper uses this same connection to ask
	// the coordinator to check the lifecycle start or present one prompt.
	OpOpenSudoTicket   = "sudo-ticket-open"
	OpRevokeSudoTicket = "sudo-ticket-revoke"
	OpCheckSudoStart   = "sudo-ticket-check-start"
	OpAskSudoPassword  = "sudo-ticket-ask-password" //nolint:gosec // Operation name, not credential material.
)

type SudoTicketRef struct {
	Session HostSessionID `json:"session"`
	Attempt string        `json:"attempt"`
}

type OpenSudoTicketResult struct {
	AskpassPath string `json:"askpassPath"`
}

type RevokeSudoTicketResult struct {
	Revoked bool `json:"revoked"`
}

type SudoStartResult struct {
	Started bool `json:"started"`
}

type SudoPasswordRequest struct {
	SudoTicketRef
	RequestID string `json:"requestId"`
	Number    int    `json:"number"`
}

type SudoPasswordAnswer struct {
	Password []byte `json:"password"`
}
