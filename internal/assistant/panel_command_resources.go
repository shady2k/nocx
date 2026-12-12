package assistant

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/content"
)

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

// systemctlReads recognises queries against the selected host's systemd.
func systemctlReads(args []string) bool {
	switch args[0] {
	case "list-units", "list-unit-files", "list-timers", "show", "status",
		"is-active", "is-enabled", "is-failed", "cat", "help":
	default:
		return false
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		option, _, _ := strings.Cut(arg, "=")
		switch option {
		case "--all", "--no-pager", "--no-legend", "--full", "--quiet",
			"--type", "--state", "--output", "--property":
		case "-p":
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
				return false
			}
			i++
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
