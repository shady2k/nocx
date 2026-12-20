package sandbox

import "path/filepath"

const launcherPath = "/usr/bin/bwrap"

func platformArgs(root string) []string {
	args := []string{
		"--unshare-all", "--unshare-user", "--disable-userns", "--new-session",
		"--die-with-parent", "--cap-drop", "ALL", "--dev", "/dev",
		"--ro-bind", "/bin", "/bin", "--ro-bind", "/usr/bin", "/usr/bin",
		"--ro-bind", "/lib", "/lib", "--ro-bind", "/usr/lib", "/usr/lib",
		"--ro-bind-try", "/lib64", "/lib64", "--ro-bind-try", "/usr/lib64", "/usr/lib64",
	}
	input := filepath.Join(root, "input")
	args = append(args, "--ro-bind", input, input)
	for _, name := range []string{"home", "tmp", "work"} {
		path := filepath.Join(root, name)
		args = append(args, "--bind", path, path)
	}
	return append(args, "--remount-ro", "/", "--chdir", filepath.Join(root, "work"), "--")
}
