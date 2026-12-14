package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	panelStreamID      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	panelJournalUnit   = regexp.MustCompile(`^[A-Za-z0-9_.@:\\-]+$`)
	panelContainerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	panelServiceUnit   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.@\\-]*\.service$`)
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

var panelSudoPrefix = [...]string{"sudo", "-A", "-k", "-u", "root", "--"}

func PanelSudoArgv(argv []string) []string {
	return slices.Concat(panelSudoPrefix[:], argv)
}

// IsPanelSudoArgv recognizes the helper's protected launch form so a literal
// exec request cannot smuggle that same launch past the grant check.
func IsPanelSudoArgv(argv []string) bool {
	return len(argv) >= len(panelSudoPrefix) && slices.Equal(argv[:len(panelSudoPrefix)], panelSudoPrefix[:])
}

// ValidPanelSudoExec limits a privileged exec to the literal commands used by
// the two panel modules. Shell commands are never accepted as sudo targets.
func ValidPanelSudoExec(privilege PanelExecPrivilege, argv []string, stdin []byte) bool {
	switch privilege {
	case PanelSystemdUnit:
		return len(argv) == 3 && len(stdin) == 0 && argv[0] == "systemctl" &&
			slices.Contains([]string{"start", "stop", "restart", "enable", "disable"}, argv[1]) &&
			len(argv[2]) <= 256 && panelServiceUnit.MatchString(argv[2])
	case PanelRootCrontab:
		return slices.Equal(argv, []string{"crontab", "-u", "root", "-"}) ||
			len(stdin) == 0 && slices.Equal(argv, []string{"crontab", "-u", "root", "-l"})
	default:
		return false
	}
}

// DigestPanelSudoExec binds the operation and its actual sudo argv and stdin.
// The relay additionally checks the captured target's carrier and lifetime.
func DigestPanelSudoExec(privilege PanelExecPrivilege, rootArgv []string, stdin []byte) string {
	invocation := struct {
		Operation string
		Target    PanelExecPrivilege
		Argv      []string
		Stdin     [sha256.Size]byte
	}{OpPanelExec, privilege, rootArgv, sha256.Sum256(stdin)}
	raw, _ := json.Marshal(invocation) // Only literal fields with supported types.
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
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
