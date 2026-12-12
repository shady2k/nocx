package assistant

import (
	"crypto/sha256"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/content"
)

var emptyPanelStdinSHA256 = fmt.Sprintf("%x", sha256.Sum256(nil))

const servicesStatusProperties = "Description,LoadState,ActiveState,SubState,UnitFileState," +
	"ActiveEnterTimestampMonotonic,MainPID,MemoryCurrent,NRestarts,Result,FragmentPath,TriggeredBy"

// The signed Services applet selects a single named service, never a glob,
// a different unit type, or an option in place of the name.
var panelServiceUnit = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.@\-]*\.service$`)

// stockPanelRead selects defaults from the invocation already classified by
// the server. The caller adds the exact argv as a rule in the normal policy.
func stockPanelRead(module string, argv []string) bool {
	switch module {
	case "services":
		switch argv[0] {
		case "systemctl":
			args := argv[1:]
			return slices.Equal(args, []string{"list-units", "--type=service", "--all", "--no-pager", "--output=json"}) ||
				slices.Equal(args, []string{"list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend"}) ||
				(len(args) == 5 && args[0] == "show" && serviceUnit(args[1]) &&
					slices.Equal(args[2:], []string{"--no-pager", "-p", servicesStatusProperties}))
		case "cat":
			return slices.Equal(argv[1:], []string{"/proc/uptime"})
		case "journalctl":
			args := argv[1:]
			return len(args) == 7 && args[0] == "-u" && serviceUnit(args[1]) &&
				slices.Equal(args[2:], []string{"-n", "200", "--no-pager", "-o", "short-iso"})
		}
	case "docker":
		return (argv[0] == "docker" || argv[0] == "podman") && stockContainerRead(argv[1:])
	}
	return false
}

func serviceUnit(unit string) bool {
	return len(unit) <= 256 && panelServiceUnit.MatchString(unit)
}

func stockContainerRead(args []string) bool {
	const jsonFormat = "{{json .}}"
	const podmanStatsFormat = "{{.ID}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.PIDs}}"
	return slices.Equal(args, []string{"--version"}) ||
		slices.Equal(args, []string{"ps", "-a", "--no-trunc", "--format", jsonFormat}) ||
		slices.Equal(args, []string{"stats", "--no-stream", "--no-trunc", "--format", jsonFormat}) ||
		slices.Equal(args, []string{"stats", "--no-stream", "--no-trunc", "--format", podmanStatsFormat})
}

// panelCommandResources extends the canonical resource parser for the admitted
// panel principal. Accept complete command forms with known operands. In
// particular, global options can select a different host, configuration or
// executable and are outside these forms.
func panelCommandResources(program string, facts []commandWordFact) []content.Resource {
	args := make([]string, len(facts))
	for i, fact := range facts {
		args[i] = fact.value
	}
	if len(args) == 0 {
		return nil
	}

	var verb content.ResourceVerb
	switch program {
	case "systemctl":
		verb = systemctlResourceVerb(args)
	case "journalctl":
		if journalQuery(args) {
			verb = content.ResourceRead
		}
	case "docker", "podman":
		verb = containerResourceVerb(args)
	case "crontab":
		if len(args) == 1 {
			switch args[0] {
			case "-l":
				verb = content.ResourceRead
			case "-":
				verb = content.ResourceWrite
			case "-r":
				verb = content.ResourceDelete
			}
		}
	case "nginx":
		if slices.Equal(args, []string{"-t"}) {
			verb = content.ResourceRead
		}
	case "git":
		return gitStatusResources(args)
	case "ss":
		if slices.Equal(args, []string{"-tulpn"}) || slices.Equal(args, []string{"-tlnp"}) {
			verb = content.ResourceRead
		}
	case "ip":
		if len(args) == 2 && args[1] == "show" &&
			slices.Contains([]string{"addr", "address", "link", "route", "rule", "neigh"}, args[0]) {
			verb = content.ResourceRead
		}
	}
	if verb == "" {
		return nil
	}
	// These facilities belong to the bound host as a whole. Their effects
	// cannot be authorized by a grant for one directory on that host.
	return []content.Resource{{Path: "/", Verb: verb}}
}

var panelObjectName = regexp.MustCompile(`^[a-zA-Z0-9_.@][a-zA-Z0-9_.@:\\-]*$`)

func systemctlResourceVerb(args []string) content.ResourceVerb {
	switch args[0] {
	case "start", "stop", "restart", "reload", "reset-failed":
		if len(args) == 2 && panelObjectName.MatchString(args[1]) {
			return content.ResourceWrite
		}
	case "mask", "disable":
		// --now stops the unit as well as changing its startup configuration.
		names := args[1:]
		if len(names) > 0 && names[0] == "--now" {
			names = names[1:]
		}
		if len(names) == 0 {
			return ""
		}
		for _, name := range names {
			if !panelObjectName.MatchString(name) {
				return ""
			}
		}
		return content.ResourceWrite
	case "daemon-reload":
		if len(args) == 1 {
			return content.ResourceWrite
		}
	default:
		if systemctlReads(args) {
			return content.ResourceRead
		}
	}
	return ""
}

var systemctlOptionList = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*(,[a-zA-Z0-9][a-zA-Z0-9-]*)*$`)

// systemctlReads recognises queries against the selected host's systemd.
// Options and unit names must stay within the forms the resolver can account for.
func systemctlReads(args []string) bool {
	acceptsUnitNames := false
	switch args[0] {
	case "list-units", "list-unit-files", "list-timers":
	case "show", "status", "is-active", "is-enabled", "is-failed", "cat":
		acceptsUnitNames = true
	default:
		return false
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			if !acceptsUnitNames || !panelObjectName.MatchString(arg) {
				return false
			}
			continue
		}
		option, value, attached := strings.Cut(arg, "=")
		switch option {
		case "--all", "--no-pager", "--no-legend", "--full", "--quiet", "--plain":
			if attached {
				return false
			}
		case "--type", "--state", "--output", "--property", "-p":
			if !attached {
				if i+1 == len(args) {
					return false
				}
				i++
				value = args[i]
			}
			if option == "--output" {
				if value != "json" {
					return false
				}
			} else if !systemctlOptionList.MatchString(value) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func journalQuery(args []string) bool {
	noPager := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--no-pager":
			noPager = true
		case "-n", "-u", "-t", "-o":
			if i+1 == len(args) {
				return false
			}
			option, value := args[i], args[i+1]
			switch option {
			case "-n":
				if _, err := strconv.ParseUint(value, 10, 32); err != nil {
					return false
				}
			case "-u", "-t":
				if !panelObjectName.MatchString(value) {
					return false
				}
			case "-o":
				if value != "short-iso" {
					return false
				}
			}
			i++
		default:
			return false
		}
	}
	return noPager
}

func containerResourceVerb(args []string) content.ResourceVerb {
	if stockContainerRead(args) {
		return content.ResourceRead
	}
	switch args[0] {
	case "ps":
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "-a", "--all", "--no-trunc":
			case "--format":
				if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
					return ""
				}
				i++
			default:
				return ""
			}
		}
		return content.ResourceRead
	case "logs":
		if len(args) == 5 && args[1] == "--tail" && args[3] == "--timestamps" &&
			panelObjectName.MatchString(args[4]) {
			if _, err := strconv.ParseUint(args[2], 10, 32); err == nil {
				return content.ResourceRead
			}
		}
	case "start", "stop", "restart", "rm":
		if len(args) == 2 && panelObjectName.MatchString(args[1]) {
			if args[0] == "rm" {
				return content.ResourceDelete
			}
			return content.ResourceWrite
		}
	}
	return ""
}

func gitStatusResources(args []string) []content.Resource {
	var directory string
	if args[0] == "-C" {
		if len(args) < 3 || !path.IsAbs(args[1]) || path.Clean(args[1]) != args[1] {
			return nil
		}
		directory, args = args[1], args[2:]
	}
	if args[0] != "status" {
		return nil
	}
	for _, arg := range args[1:] {
		switch arg {
		case "--porcelain", "--porcelain=v1", "--porcelain=v2", "--short", "--branch", "-z":
		default:
			return nil
		}
	}
	// Git may discover the worktree above -C. Account for the host boundary
	// and retain the explicit directory for the policy's protected-path check.
	resources := []content.Resource{{Path: "/", Verb: content.ResourceRead}}
	if directory != "" {
		resources = append(resources, content.Resource{Path: directory, Verb: content.ResourceRead})
	}
	return resources
}
