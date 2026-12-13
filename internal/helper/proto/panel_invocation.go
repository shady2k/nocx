package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

var (
	panelStreamID      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	panelJournalUnit   = regexp.MustCompile(`^[A-Za-z0-9_.@:\\-]+$`)
	panelContainerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

func ValidPanelStreamID(id string) bool { return panelStreamID.MatchString(id) }

// PanelLogsArgv is the shared invocation builder used before approval and
// again on the host that will execute it.
func PanelLogsArgv(params PanelStreamParams) []string {
	if params.Kind != "logs.follow" || len(params.Target) > 4096 ||
		strings.ContainsAny(params.Target, "\x00\r\n") {
		return nil
	}
	switch params.Source {
	case "journal":
		args := []string{"journalctl", "-f", "-n", "200", "-o", "short-iso", "--no-pager"}
		if params.Target == "" {
			return args
		}
		if panelJournalUnit.MatchString(params.Target) {
			return append(args, "--unit="+params.Target)
		}
	case "file":
		if path.IsAbs(params.Target) && path.Clean(params.Target) == params.Target {
			return []string{"tail", "-F", "-n", "200", "--", params.Target}
		}
	case "docker":
		if panelContainerName.MatchString(params.Target) {
			return []string{"docker", "logs", "--follow", "--tail", "200", params.Target}
		}
	}
	return nil
}

func PanelSudoArgv(argv []string) []string {
	return append([]string{"sudo", "-A", "-k", "-u", "root", "--"}, argv...)
}

// DigestPanelSudo hashes the actual root argv, including argument boundaries,
// plus the stream it serves. The coordinator separately binds the grant to its
// captured helper client, session, window and panel module.
func DigestPanelSudo(params PanelStreamParams, rootArgv []string) string {
	params.Sudo = nil
	invocation := struct {
		Params PanelStreamParams
		Argv   []string
	}{params, rootArgv}
	raw, _ := json.Marshal(invocation) // This type contains only strings and slices of strings.
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
