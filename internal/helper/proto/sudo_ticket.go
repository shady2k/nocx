package proto

import "strings"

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

// PanelSudoRef is issued by nocx after effect approval. The authenticated
// helper connection and invocation are checked again on each reverse call.
type PanelSudoRef struct {
	OperationID string `json:"operationId"`
	Attempt     string `json:"attempt"`
}

// PanelSudoAttemptPrefix lets the existing renderer password notification
// select the window prompt without a synthetic terminal attempt.
const PanelSudoAttemptPrefix = "panel-"

func ValidPanelSudoAttempt(attempt string) bool {
	id, ok := strings.CutPrefix(attempt, PanelSudoAttemptPrefix)
	return ok && ValidPanelStreamID(id)
}

type PanelSudoInvocation struct {
	PanelSudoRef
	Digest string `json:"digest"`
}

type SudoCheckStartRequest struct {
	*SudoTicketRef
	Panel *PanelSudoInvocation `json:"panel,omitempty"`
}

type SudoStartResult struct {
	Started bool `json:"started"`
}

type SudoPasswordRequest struct {
	*SudoTicketRef
	Panel     *PanelSudoInvocation `json:"panel,omitempty"`
	RequestID string               `json:"requestId"`
	Number    int                  `json:"number"`
}

type SudoPasswordAnswer struct {
	Password []byte `json:"password"`
}
